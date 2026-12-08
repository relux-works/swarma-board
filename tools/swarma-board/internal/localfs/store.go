// Package localfs stores a board and its resources in a locked directory.
package localfs

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/relux-works/swarma-board/internal/domain"
	"github.com/relux-works/swarma-board/internal/model"
)

type Store struct{ *domain.Engine }

type backend struct {
	diskBlobs
	dir string
}

func (b *backend) Mode() string   { return "local" }
func (b *backend) Target() string { return b.dir }
func (b *backend) Close() error   { return b.root.Close() }

func Init(dir, project string) (*Store, error)         { return open(dir, project, true, false) }
func Open(dir string) (*Store, error)                  { return open(dir, "", false, true) }
func OpenOrCreate(dir, project string) (*Store, error) { return open(dir, project, true, true) }

func open(dir, project string, create, existing bool) (*Store, error) {
	if create && !existing && !model.ValidProjectID(project) {
		return nil, model.NewError(model.ErrInvalidRequest, "invalid project ID")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if create {
		if err := os.MkdirAll(abs, 0755); err != nil {
			return nil, err
		}
	}
	abs, err = filepath.EvalSymlinks(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, model.NewError(model.ErrNotFound, "store directory missing")
	}
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(abs)
	if err != nil {
		return nil, err
	}
	b := &backend{dir: abs, diskBlobs: diskBlobs{root: root}}
	err = b.locked(context.Background(), true, func() error {
		_, err := root.Stat("board.json")
		if err == nil {
			if !existing {
				return model.NewError(model.ErrAlreadyExists, "board already exists")
			}
			return b.recover()
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if !create {
			return model.NewError(model.ErrNotFound, "board.json missing")
		}
		if !model.ValidProjectID(project) {
			return model.NewError(model.ErrInvalidRequest, "invalid project ID")
		}
		resources, err := b.openDirectory("resources", true)
		if err != nil {
			return err
		}
		if err = resources.Close(); err != nil {
			return err
		}
		now := time.Now().UTC()
		return b.save(&model.BoardState{Project: project, SchemaVersion: model.SchemaVersion, Counters: map[string]uint64{}, Elements: []model.Element{}, CreatedAt: now, UpdatedAt: now})
	})
	if err != nil {
		root.Close()
		return nil, err
	}
	return &Store{domain.NewEngine(b, time.Now)}, nil
}

// Keep one process lock per canonical path while any operation uses it.
type pathLock struct {
	sync.RWMutex
	users int
}

var registry = struct {
	sync.Mutex
	paths map[string]*pathLock
}{paths: map[string]*pathLock{}}

func retain(path string) (*pathLock, func()) {
	registry.Lock()
	l := registry.paths[path]
	if l == nil {
		l = &pathLock{}
		registry.paths[path] = l
	}
	l.users++
	registry.Unlock()
	return l, func() {
		registry.Lock()
		defer registry.Unlock()
		l.users--
		if l.users == 0 {
			delete(registry.paths, path)
		}
	}
}

func retry(ctx context.Context, try func() (bool, error)) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		ok, err := try()
		if ok || err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func (b *backend) locked(ctx context.Context, exclusive bool, fn func() error) error {
	l, drop := retain(b.dir)
	defer drop()
	try, unlock := l.TryRLock, l.RUnlock
	if exclusive || processScopedLock {
		try, unlock = l.TryLock, l.Unlock
	}
	if err := retry(ctx, func() (bool, error) { return try(), nil }); err != nil {
		return err
	}
	defer unlock()
	f, err := b.root.OpenFile("board.lock", os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	release, err := fileLock(ctx, f, exclusive)
	if err != nil {
		return err
	}
	defer release()
	return fn()
}

func (b *backend) load() (model.BoardState, error) {
	var s model.BoardState
	data, err := b.root.ReadFile("board.json")
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	return s, err
}

func (b *backend) save(s *model.BoardState) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return b.atomicWrite("board.json", append(data, '\n'))
}

func (b *backend) Load(ctx context.Context) (model.BoardState, error) {
	var state model.BoardState
	err := b.View(ctx, func(s *model.BoardState, _ domain.BlobStore) error { state = *s; return nil })
	return state, err
}

func (b *backend) View(ctx context.Context, fn func(*model.BoardState, domain.BlobStore) error) error {
	// Upgrade only when a writer exited with an unfinished blob transaction.
	recoveryNeeded := errors.New("pending transaction")
	for {
		err := b.locked(ctx, false, func() error {
			if _, err := b.root.Lstat(journalName); err == nil {
				return recoveryNeeded
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			s, err := b.load()
			if err != nil {
				return err
			}
			return fn(&s, &b.diskBlobs)
		})
		if err != recoveryNeeded {
			return err
		}
		if err = b.locked(ctx, true, b.recover); err != nil {
			return err
		}
	}
}

func (b *backend) Update(ctx context.Context, expected *model.Revision, fn func(*model.BoardState) error) (model.Revision, error) {
	return b.UpdateWithBlobs(ctx, expected, func(s *model.BoardState, _ domain.BlobStore) error { return fn(s) })
}

func (b *backend) UpdateWithBlobs(ctx context.Context, expected *model.Revision, fn func(*model.BoardState, domain.BlobStore) error) (model.Revision, error) {
	var rev model.Revision
	err := b.locked(ctx, true, func() error {
		if err := b.recover(); err != nil {
			return err
		}
		s, err := b.load()
		if err != nil {
			return err
		}
		rev = s.Revision
		if expected != nil && *expected != rev {
			return model.ErrorWithDetails(model.ErrRevisionConflict, "board revision changed", map[string]any{"expected": *expected, "actual": rev})
		}
		if rev == ^model.Revision(0) {
			return model.NewError(model.ErrStorageError, "revision exhausted")
		}
		tx := &blobTx{diskBlobs: b.diskBlobs, base: rev, seen: map[string]bool{}}
		err = fn(&s, tx)
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			s.Revision = rev + 1
			err = b.save(&s)
		}
		if err != nil {
			if tx.started {
				return errors.Join(err, b.recover())
			}
			return err
		}
		rev = s.Revision
		if tx.started {
			return b.finishJournal()
		}
		return nil
	})
	return rev, err
}
