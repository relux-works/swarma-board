package localfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/relux-works/swarma-board/internal/model"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantCode(t *testing.T, err error, code string) *model.Error {
	t.Helper()
	e, ok := model.AsError(err)
	if !ok || e.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
	return e
}

func initStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Init(dir, "fixture")
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func openStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func task(t *testing.T, s *Store) model.Element {
	t.Helper()
	el, _, err := s.Create(t.Context(), model.CreateInput{Type: "task", Title: "work"}, nil)
	must(t, err)
	return el
}

func TestLifecycle(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "nested", "store")
	_, err := Open(dir)
	wantCode(t, err, model.ErrNotFound)
	_, err = Init(dir, "INVALID")
	wantCode(t, err, model.ErrInvalidRequest)
	s, err := OpenOrCreate(dir, "fixture")
	must(t, err)
	defer s.Close()
	_, err = Init(dir, "fixture")
	wantCode(t, err, model.ErrAlreadyExists)
	also, err := OpenOrCreate(dir, "unused")
	must(t, err)
	defer also.Close()
	el := task(t, s)
	got, rev, err := also.Get(ctx, "task-001")
	must(t, err)
	if got.ID != el.ID || rev != 1 {
		t.Fatal(got, rev)
	}
	info, err := s.Info(ctx)
	must(t, err)
	abs, err := filepath.EvalSymlinks(dir)
	must(t, err)
	if info.Project != "fixture" || info.Mode != "local" || info.Target != abs || info.Revision != rev {
		t.Fatal(info)
	}
	for _, name := range []string{"board.json", "board.lock", "resources"} {
		_, err := os.Stat(filepath.Join(dir, name))
		must(t, err)
	}
	r, err := s.Diagnose(ctx)
	must(t, err)
	if !r.Healthy || r.Revision != rev {
		t.Fatal(r)
	}
}

func TestConcurrentClaimAndCAS(t *testing.T) {
	const count = 24
	ctx := t.Context()
	dir := t.TempDir()
	s := initStore(t, dir)
	other := openStore(t, dir)
	el := task(t, s)
	run := func(fn func(*Store, int) error, conflict string) {
		t.Helper()
		errs := make(chan error, count)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range count {
			wg.Add(1)
			go func() { defer wg.Done(); <-start; stores := [2]*Store{s, other}; errs <- fn(stores[i%2], i) }()
		}
		close(start)
		wg.Wait()
		close(errs)
		winners := 0
		for err := range errs {
			if err == nil {
				winners++
			} else {
				e := wantCode(t, err, conflict)
				if conflict == model.ErrAlreadyClaimed && e.Details["current_assignee"] == nil {
					t.Fatal(e)
				}
			}
		}
		if winners != 1 {
			t.Fatalf("winners %d", winners)
		}
	}
	run(func(store *Store, i int) error {
		_, _, err := store.Claim(ctx, "task-001", model.ClaimInput{Assignee: fmt.Sprintf("worker-%d", i)}, nil)
		return err
	}, model.ErrAlreadyClaimed)
	got, rev, err := s.Get(ctx, el.ID)
	must(t, err)
	if got.Assignee == "" || got.Status != "in_progress" || rev != 2 {
		t.Fatal(got, rev)
	}
	run(func(store *Store, i int) error {
		_, _, err := store.AddNote(ctx, el.ID, "worker", fmt.Sprint(i), &rev)
		return err
	}, model.ErrRevisionConflict)
	got, next, err := s.Get(ctx, el.ID)
	must(t, err)
	if next != rev+1 || len(got.Notes) != 1 {
		t.Fatal(got, next)
	}
}

func TestOSLockHelper(t *testing.T) {
	dir := os.Getenv("BOARD_TEST_LOCK_DIR")
	if dir == "" {
		t.Skip("subprocess helper")
	}
	f, err := os.OpenFile(filepath.Join(dir, "board.lock"), os.O_RDWR, 0)
	must(t, err)
	defer f.Close()
	unlock, err := fileLock(t.Context(), f, true)
	must(t, err)
	defer unlock()
	must(t, os.WriteFile(filepath.Join(dir, "ready"), nil, 0600))
	_, err = io.Copy(io.Discard, os.Stdin)
	must(t, err)
}

func TestLockWaitHonorsContext(t *testing.T) {
	dir := t.TempDir()
	s := initStore(t, dir)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOSLockHelper$")
	cmd.Env = append(os.Environ(), "BOARD_TEST_LOCK_DIR="+dir)
	in, err := cmd.StdinPipe()
	must(t, err)
	must(t, cmd.Start())
	defer func() { must(t, in.Close()); must(t, cmd.Wait()) }()
	ready, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err = retry(ready, func() (bool, error) {
		_, err := os.Stat(filepath.Join(dir, "ready"))
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	})
	must(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = s.Info(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, _, err = s.Create(ctx, model.CreateInput{Type: "task", Title: "work"}, nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestBlobTraversalAndSymlinks(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := initStore(t, dir)
	el := task(t, s)
	attach := func(name, data string) error {
		_, _, err := s.AttachResource(ctx, "task-001", model.ResourceInput{Name: name, Kind: "file"}, strings.NewReader(data), nil)
		return err
	}
	for _, name := range []string{"../outside", "/absolute", "a/../../outside", "a\\b", "a//b", "./file", "a/", "a\x00b"} {
		wantCode(t, attach(name, "bad"), model.ErrInvalidResource)
		_, _, err := s.ReadResource(ctx, el.ID, name)
		wantCode(t, err, model.ErrInvalidResource)
		_, err = s.RemoveResource(ctx, el.ID, name, nil)
		wantCode(t, err, model.ErrInvalidResource)
	}
	must(t, attach("nested/proof", "before"))
	path := filepath.Join(dir, "resources", el.ID, "nested", "proof")
	out := filepath.Join(t.TempDir(), "outside")
	must(t, os.WriteFile(out, []byte("untouched"), 0600))
	must(t, os.Remove(path))
	must(t, os.Symlink(out, path))
	wantCode(t, attach("nested/proof", "overwrite"), model.ErrInvalidResource)
	_, _, err := s.ReadResource(ctx, el.ID, "nested/proof")
	wantCode(t, err, model.ErrInvalidResource)
	_, err = s.RemoveResource(ctx, el.ID, "nested/proof", nil)
	wantCode(t, err, model.ErrInvalidResource)
	must(t, os.Symlink(filepath.Dir(out), filepath.Join(dir, "resources", el.ID, "alias")))
	wantCode(t, attach("alias/outside", "overwrite"), model.ErrInvalidResource)
	data, err := os.ReadFile(out)
	must(t, err)
	if string(data) != "untouched" {
		t.Fatal(string(data))
	}
	must(t, os.Remove(path))
	report, err := s.Diagnose(ctx)
	must(t, err)
	if report.Healthy || !slices.Contains(report.Problems, model.Problem{ElementID: el.ID, TargetID: "nested/proof", Reason: "missing_blob"}) {
		t.Fatal(report)
	}
	must(t, attach("nested/proof", "restored"))
	_, err = s.Delete(ctx, el.ID, nil)
	must(t, err)
	if _, err = os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestResourceTransactions(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := initStore(t, dir)
	el := task(t, s)
	attach := func(name, data string) {
		t.Helper()
		_, _, err := s.AttachResource(ctx, el.ID, model.ResourceInput{Name: name, Kind: "file"}, strings.NewReader(data), nil)
		must(t, err)
	}
	attach("first", "before")
	before, err := s.Export(ctx)
	must(t, err)
	attach("first", "after")
	attach("later", "file")
	changes, err := s.Export(ctx)
	must(t, err)
	_, err = s.Import(ctx, before, nil)
	must(t, err)
	want, err := s.Export(ctx)
	must(t, err)
	// Fail the second blob after the first overwrite. Both metadata and the
	// earlier blob must remain at the previous revision.
	bad := filepath.Join(dir, "resources", el.ID, "later")
	must(t, os.Symlink("first", bad))
	_, err = s.Import(ctx, changes, nil)
	wantCode(t, err, model.ErrInvalidResource)
	got, err := s.Export(ctx)
	must(t, err)
	if !reflect.DeepEqual(want, got) {
		t.Fatal(got)
	}
	must(t, os.Remove(bad))
	stale := got.Revision - 1
	_, err = s.Import(ctx, changes, &stale)
	wantCode(t, err, model.ErrRevisionConflict)
	_, err = s.Import(ctx, changes, &got.Revision)
	must(t, err)
	// An open reader keeps the original file across an atomic overwrite.
	_, r, err := s.ReadResource(ctx, el.ID, "first")
	must(t, err)
	attach("first", "replacement")
	data, err := io.ReadAll(r)
	must(t, err)
	must(t, r.Close())
	if string(data) != "after" {
		t.Fatal(string(data))
	}
	_, err = s.Delete(ctx, el.ID, nil)
	must(t, err)
	if _, err = os.Stat(filepath.Join(dir, "resources", el.ID)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestJournalRecovery(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprintf("committed-%t", committed), func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			s := initStore(t, dir)
			el := task(t, s)
			_, rev, err := s.AttachResource(ctx, el.ID, model.ResourceInput{Kind: "file", Name: "proof"}, strings.NewReader("old"), nil)
			must(t, err)
			root, err := os.OpenRoot(dir)
			must(t, err)
			b := &backend{dir: dir, diskBlobs: diskBlobs{root: root}}
			defer b.Close()
			// Leave the on-disk state that exists just before or after board rename.
			err = b.locked(ctx, true, func() error {
				tx := blobTx{diskBlobs: b.diskBlobs, base: rev, seen: map[string]bool{}}
				if err := tx.WriteBlob(ctx, el.ID, "proof", []byte("new")); err != nil {
					return err
				}
				if committed {
					state, err := b.load()
					if err != nil {
						return err
					}
					state.Revision++
					return b.save(&state)
				}
				return nil
			})
			must(t, err)
			_, r, err := s.ReadResource(ctx, el.ID, "proof")
			must(t, err)
			data, err := io.ReadAll(r)
			must(t, err)
			must(t, r.Close())
			want := "old"
			if committed {
				want = "new"
			}
			if string(data) != want {
				t.Fatal(string(data))
			}
			if _, err := os.Lstat(filepath.Join(dir, journalName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
		})
	}
}

func TestLinkedWorktreeDiscovery(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(t, err)
	mainRoot := filepath.Join(root, "main")
	linkedRoot := filepath.Join(root, "linked")
	hooks := filepath.Join(root, "hooks")
	for _, p := range []string{mainRoot, linkedRoot, hooks} {
		must(t, os.Mkdir(p, 0755))
	}
	git := func(dir string, args ...string) {
		t.Helper()
		args = append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture", "-c", "commit.gpgSign=false", "-c", "core.hooksPath=" + hooks}, args...)
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	config := filepath.Join(mainRoot, ".swarma-board.json")
	must(t, os.WriteFile(config, []byte(`{"store":"shared/store","project":"fixture"}`), 0600))
	for _, repo := range []string{"one", "two"} {
		main := filepath.Join(mainRoot, repo)
		wt := filepath.Join(linkedRoot, repo)
		must(t, os.Mkdir(main, 0755))
		git(main, "init", "-q")
		git(main, "commit", "-q", "--allow-empty", "-m", "fixture")
		git(main, "worktree", "add", "-q", "--detach", wt)
		cwd := filepath.Join(wt, "src", "lib")
		must(t, os.MkdirAll(cwd, 0755))
		want := Discovery{Kind: "config", Store: filepath.Join(mainRoot, "shared", "store"), Project: "fixture", ConfigFile: config, WorktreeRoot: wt}
		got, err := Discover(cwd)
		must(t, err)
		if got != want {
			t.Fatalf("got %+v want %+v", got, want)
		}
		// Git's conventional worktrees/<name> layout is also sufficient.
		dotGit, err := os.ReadFile(filepath.Join(wt, ".git"))
		must(t, err)
		admin := strings.TrimSpace(strings.TrimPrefix(string(dotGit), "gitdir:"))
		must(t, os.Remove(filepath.Join(admin, "commondir")))
		got, err = Discover(cwd)
		must(t, err)
		if got != want {
			t.Fatal(got)
		}
		local := filepath.Join(wt, ".swarma-board")
		initStore(t, local)
		got, err = Discover(cwd)
		must(t, err)
		if got.Kind != "store" || got.Store != local || got.Project != "fixture" {
			t.Fatal(got)
		}
	}
	got, err := Discover(root)
	must(t, err)
	if got != (Discovery{}) {
		t.Fatal(got)
	}
	got, err = Discover(mainRoot)
	must(t, err)
	if got.ConfigFile != config || got.WorktreeRoot != "" {
		t.Fatal(got)
	}
}

func TestFileNamesPreserveDistinctContents(t *testing.T) {
	dir := t.TempDir()
	s := initStore(t, dir)
	el := task(t, s)
	write := func(name, data string) error {
		_, _, err := s.AttachResource(t.Context(), el.ID, model.ResourceInput{Kind: "file", Name: name}, strings.NewReader(data), nil)
		return err
	}
	must(t, write("docs/file", "original"))
	_, err := os.Stat(filepath.Join(dir, "resources", el.ID, "DOCS", "FILE"))
	insensitive := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, name := range []string{"docs/FILE", "DOCS/file"} {
		err := write(name, "different")
		if insensitive {
			wantCode(t, err, model.ErrInvalidResource)
		} else {
			must(t, err)
		}
	}
	snap, err := s.Export(t.Context())
	must(t, err)
	if string(snap.Blobs[el.ID+"/docs/file"]) != "original" {
		t.Fatal("aliased overwrite")
	}
}

func TestDiscoverRemoteConfig(t *testing.T) {
	for _, url := range []string{"http://127.0.0.1:8642", "https://board.example.invalid", "unix:///tmp/board.sock"} {
		dir := t.TempDir()
		sub := filepath.Join(dir, "backend", "pkg")
		must(t, os.MkdirAll(sub, 0o755))
		cfg := filepath.Join(dir, ".swarma-board.json")
		must(t, os.WriteFile(cfg, []byte(`{"store":"`+url+`","project":"note-hub"}`), 0o600))
		got, err := Discover(sub)
		must(t, err)
		if got.Kind != "remote" || got.Store != url || got.Project != "note-hub" || got.ConfigFile != cfg {
			t.Fatalf("Discover(%q) = %+v, want remote store %q", sub, got, url)
		}
	}
}
