package localfs

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/relux-works/swarma-board/internal/model"
)

type diskBlobs struct{ root *os.Root }

func (d diskBlobs) atomicWrite(path string, data []byte) error {
	// Keep the temporary file on the destination filesystem.
	temp := ".write-" + rand.Text()
	f, err := d.root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer d.root.Remove(temp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	return d.root.Rename(temp, path)
}

func blobPath(id, name string) (string, error) {
	if !model.ValidElementID(id) {
		return "", model.NewError(model.ErrInvalidResource, "invalid blob element ID")
	}
	if err := model.ValidateResourceName(name); err != nil {
		return "", err
	}
	local, err := filepath.Localize(name)
	if err != nil {
		return "", model.NewError(model.ErrInvalidResource, "invalid local resource name")
	}
	return filepath.Join("resources", strings.ToUpper(id), local), nil
}

// Pin each directory before descending. Comparing the opened directory to the
// lstat result prevents a concurrent symlink replacement from redirecting I/O.
func (d diskBlobs) openDirectory(path string, create bool) (*os.Root, error) {
	parent, err := d.root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	for index, part := range strings.Split(path, string(filepath.Separator)) {
		next, err := openChild(parent, part, create, create && index >= 2)
		parent.Close()
		if err != nil {
			return nil, err
		}
		parent = next
	}
	return parent, nil
}

func openChild(parent *os.Root, part string, create, checkName bool) (*os.Root, error) {
	info, err := parent.Lstat(part)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err = parent.Mkdir(part, 0755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		info, err = parent.Lstat(part)
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, unsafePath(part)
	}
	if checkName {
		if err := exactName(parent, part); err != nil {
			return nil, err
		}
	}
	child, err := parent.OpenRoot(part)
	if err != nil {
		return nil, err
	}
	opened, err := child.Stat(".")
	if err == nil && !os.SameFile(info, opened) {
		err = unsafePath(part)
	}
	if err != nil {
		child.Close()
		return nil, err
	}
	return child, nil
}

// A case-insensitive filesystem can resolve two model resource names to one
// file. Reject such aliases before they overwrite another resource's bytes.
func exactName(parent *os.Root, name string) error {
	dir, err := parent.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	for {
		names, err := dir.Readdirnames(64)
		if slices.Contains(names, name) {
			return nil
		}
		if err == io.EOF {
			return model.NewError(model.ErrInvalidResource, "resource spelling aliases another path: "+name)
		}
		if err != nil {
			return err
		}
	}
}

func unsafePath(name string) error {
	return model.NewError(model.ErrInvalidResource, "unsafe resource path: "+name)
}

func fileInfo(dir *os.Root, name string) (fs.FileInfo, error) {
	info, err := dir.Lstat(name)
	if err == nil && !info.Mode().IsRegular() {
		return nil, unsafePath(name)
	}
	return info, err
}

func (d diskBlobs) blobDir(ctx context.Context, id, name string, create bool) (*os.Root, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	path, err := blobPath(id, name)
	if err != nil {
		return nil, "", err
	}
	dir, err := d.openDirectory(filepath.Dir(path), create)
	return dir, filepath.Base(path), err
}

func (d diskBlobs) HasBlob(ctx context.Context, id, name string) (bool, error) {
	dir, base, err := d.blobDir(ctx, id, name, false)
	if err == nil {
		defer dir.Close()
		_, err = fileInfo(dir, base)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (d diskBlobs) ReadBlob(ctx context.Context, id, name string) (io.ReadCloser, error) {
	dir, base, err := d.blobDir(ctx, id, name, false)
	var info fs.FileInfo
	if err == nil {
		defer dir.Close()
		info, err = fileInfo(dir, base)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, model.NewError(model.ErrNotFound, "blob missing: "+name)
	}
	if err != nil {
		return nil, err
	}
	f, err := dir.Open(base)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err == nil && !os.SameFile(info, opened) {
		err = unsafePath(name)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (d diskBlobs) WriteBlob(ctx context.Context, id, name string, data []byte) error {
	dir, base, err := d.blobDir(ctx, id, name, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err = fileInfo(dir, base); err == nil {
		if err := exactName(dir, base); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return (diskBlobs{dir}).atomicWrite(base, data)
}

func (d diskBlobs) DeleteBlob(ctx context.Context, id, name string) error {
	dir, base, err := d.blobDir(ctx, id, name, false)
	if err == nil {
		defer dir.Close()
		_, err = fileInfo(dir, base)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = dir.Remove(base); err != nil {
		return err
	}
	path, _ := blobPath(id, name)
	for child := filepath.Dir(path); child != "resources"; child = filepath.Dir(child) {
		parent, err := d.openDirectory(filepath.Dir(child), false)
		if err != nil {
			break
		}
		err = parent.Remove(filepath.Base(child))
		parent.Close()
		if err != nil {
			break
		}
	}
	return nil
}

const journalName = ".blob-transaction"

type blobTx struct {
	diskBlobs
	base    model.Revision
	started bool
	seen    map[string]bool
}

type undoEntry struct {
	ID      string
	Name    string
	Existed bool
}

// Each before-image and its record precede the corresponding blob change.
// board.json's rename is the commit point for all changes in the journal.
func (t *blobTx) remember(ctx context.Context, id, name string) error {
	path, err := blobPath(id, name)
	if err != nil {
		return err
	}
	if t.seen[path] {
		return nil
	}
	exists, err := t.HasBlob(ctx, id, name)
	if err != nil {
		return err
	}
	if !t.started {
		temp := ".journal-" + rand.Text()
		if err := t.root.Mkdir(temp, 0700); err != nil {
			return err
		}
		defer t.root.RemoveAll(temp)
		base, err := json.Marshal(t.base)
		if err != nil {
			return err
		}
		if err := t.atomicWrite(filepath.Join(temp, "revision"), base); err != nil {
			return err
		}
		if err := t.root.Rename(temp, journalName); err != nil {
			return err
		}
		t.started = true
	}
	prefix := filepath.Join(journalName, fmt.Sprintf("%08d", len(t.seen)))
	if exists {
		dir, base, err := t.blobDir(ctx, id, name, true)
		if err != nil {
			return err
		}
		err = exactName(dir, base)
		dir.Close()
		if err != nil {
			return err
		}
		// Read through the same checked descriptors as a normal resource read.
		reader, err := t.ReadBlob(ctx, id, name)
		if err != nil {
			return err
		}
		backup, err := io.ReadAll(io.LimitReader(reader, model.MaxResourceBytes+1))
		err = errors.Join(err, reader.Close())
		if err != nil {
			return err
		}
		if len(backup) > model.MaxResourceBytes {
			return model.NewError(model.ErrPayloadTooLarge, name)
		}
		if err := t.atomicWrite(prefix+".old", backup); err != nil {
			return err
		}
	}
	record, err := json.Marshal(undoEntry{id, name, exists})
	if err != nil {
		return err
	}
	if err := t.atomicWrite(prefix+".json", record); err != nil {
		return err
	}
	t.seen[path] = true
	return nil
}

func (t *blobTx) WriteBlob(ctx context.Context, id, name string, data []byte) error {
	if err := t.remember(ctx, id, name); err != nil {
		return err
	}
	return t.diskBlobs.WriteBlob(ctx, id, name, data)
}

func (t *blobTx) DeleteBlob(ctx context.Context, id, name string) error {
	if err := t.remember(ctx, id, name); err != nil {
		return err
	}
	return t.diskBlobs.DeleteBlob(ctx, id, name)
}

func (b *backend) finishJournal() error {
	trash := ".retired-" + rand.Text()
	if err := b.root.Rename(journalName, trash); err != nil {
		return err
	}
	return b.root.RemoveAll(trash)
}

func (b *backend) recover() error {
	info, err := b.root.Lstat(journalName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return model.NewError(model.ErrStorageError, "invalid blob journal")
	}
	data, err := b.root.ReadFile(filepath.Join(journalName, "revision"))
	if err != nil {
		return err
	}
	var base model.Revision
	if err = json.Unmarshal(data, &base); err != nil {
		return err
	}
	s, err := b.load()
	if err != nil {
		return err
	}
	if s.Revision == base {
		dir, err := b.root.Open(journalName)
		if err != nil {
			return err
		}
		names, err := dir.Readdirnames(-1)
		err = errors.Join(err, dir.Close())
		if err != nil {
			return err
		}
		slices.Sort(names)
		for i := len(names) - 1; i >= 0; i-- {
			name := names[i]
			if !strings.HasSuffix(name, ".json") {
				continue
			}
			p := filepath.Join(journalName, name)
			data, err := b.root.ReadFile(p)
			if err != nil {
				return err
			}
			var entry undoEntry
			if err = json.Unmarshal(data, &entry); err != nil {
				return err
			}
			if entry.Existed {
				data, err = b.root.ReadFile(strings.TrimSuffix(p, ".json") + ".old")
				if err != nil {
					return err
				}
				err = b.WriteBlob(context.Background(), entry.ID, entry.Name, data)
			} else {
				err = b.DeleteBlob(context.Background(), entry.ID, entry.Name)
			}
			if err != nil {
				return err
			}
			// A restart during rollback resumes at the first remaining record.
			if err := b.root.Remove(p); err != nil {
				return err
			}

		}
	}
	return b.finishJournal()
}
