package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/relux-works/swarma-board/internal/model"
)

type fakeProvider struct {
	revision    model.Revision
	entries     map[string]model.Element
	blobs       map[string][]byte
	projects    map[string]bool
	lastCreate  model.CreateInput
	lastPatch   model.UpdatePatch
	lastFilter  model.ListFilter
	lastPlan    model.PlanOptions
	lastFront   model.FrontierOptions
	lastRelease model.ReleaseInput
	infoErr     error
	noteErr     error
	closeErr    error
	badPlan     bool
	unhealthy   bool
	closes      int
}

var _ RemoteProvider = (*fakeProvider)(nil)

func (f *fakeProvider) Info(context.Context) (model.BoardInfo, error) {
	return model.BoardInfo{Project: "product", Mode: "local", Revision: f.revision, TotalElements: len(f.entries)}, f.infoErr
}

func (f *fakeProvider) List(_ context.Context, filter model.ListFilter) ([]model.Element, model.Revision, error) {
	f.lastFilter = filter
	return slices.Collect(maps.Values(f.entries)), f.revision, nil
}

func (f *fakeProvider) Get(_ context.Context, id string) (model.Element, model.Revision, error) {
	element, ok := f.entries[id]
	if !ok {
		return model.Element{}, f.revision, model.NewError(model.ErrNotFound, "element missing")
	}
	return element, f.revision, nil
}

func (f *fakeProvider) guard(expected *model.Revision) error {
	if expected != nil && *expected != f.revision {
		return model.NewError(model.ErrRevisionConflict, "revision changed")
	}
	return nil
}

func (f *fakeProvider) advance() model.Revision {
	f.revision++
	return f.revision
}

func (f *fakeProvider) change(ctx context.Context, id string, expected *model.Revision, apply func(*model.Element) error) (model.Element, model.Revision, error) {
	if err := f.guard(expected); err != nil {
		return model.Element{}, f.revision, err
	}
	element, _, err := f.Get(ctx, id)
	if err == nil {
		err = apply(&element)
	}
	if err != nil {
		return model.Element{}, f.revision, err
	}
	f.entries[id] = element
	return element, f.advance(), nil
}

func (f *fakeProvider) Create(_ context.Context, in model.CreateInput, expected *model.Revision) (model.Element, model.Revision, error) {
	if err := f.guard(expected); err != nil {
		return model.Element{}, f.revision, err
	}
	f.lastCreate = in
	id := fmt.Sprintf("%s-%03d", strings.ToUpper(in.Type), len(f.entries)+1)
	element := model.Element{
		ID: id, Title: in.Title, Type: in.Type, Status: model.StatusOpen, Priority: in.Priority,
		ParentID: in.ParentID, Repo: in.Repo, Description: in.Description,
		AcceptanceCriteria: in.AcceptanceCriteria, Labels: in.Labels, BlockedBy: in.BlockedBy,
	}
	for _, text := range in.Checklist {
		element.Checklist = append(element.Checklist, model.ChecklistItem{Text: text})
	}
	f.entries[id] = element
	return element, f.advance(), nil
}

func (f *fakeProvider) Update(ctx context.Context, id string, patch model.UpdatePatch, expected *model.Revision) (model.Element, model.Revision, error) {
	f.lastPatch = patch
	return f.change(ctx, id, expected, func(e *model.Element) error {
		for field, value := range map[*string]*string{
			&e.Title: patch.Title, &e.Description: patch.Description, &e.AcceptanceCriteria: patch.AcceptanceCriteria,
			&e.Status: patch.Status, &e.Priority: patch.Priority, &e.ParentID: patch.ParentID,
			&e.Repo: patch.Repo, &e.Assignee: patch.Assignee, &e.Branch: patch.Branch, &e.CommitSHA: patch.CommitSHA,
		} {
			if value != nil {
				*field = *value
			}
		}
		e.Labels = append(e.Labels, patch.AddLabels...)
		e.Labels = slices.DeleteFunc(e.Labels, func(label string) bool { return slices.Contains(patch.RemoveLabels, label) })
		if patch.Note != nil {
			e.Notes = append(e.Notes, model.Note{Author: patch.NoteAuthor, Text: *patch.Note})
		}
		return nil
	})
}

func (f *fakeProvider) Delete(ctx context.Context, id string, expected *model.Revision) (model.Revision, error) {
	if err := f.guard(expected); err != nil {
		return f.revision, err
	}
	if _, _, err := f.Get(ctx, id); err != nil {
		return f.revision, err
	}
	delete(f.entries, id)
	return f.advance(), nil
}

func (f *fakeProvider) Link(ctx context.Context, id, blocker string, expected *model.Revision) (model.Element, model.Revision, error) {
	return f.change(ctx, id, expected, func(e *model.Element) error {
		e.BlockedBy = append(e.BlockedBy, blocker)
		return nil
	})
}

func (f *fakeProvider) Unlink(ctx context.Context, id, blocker string, expected *model.Revision) (model.Element, model.Revision, error) {
	return f.change(ctx, id, expected, func(e *model.Element) error {
		e.BlockedBy = slices.DeleteFunc(e.BlockedBy, func(target string) bool { return target == blocker })
		return nil
	})
}

func (f *fakeProvider) Claim(ctx context.Context, id string, in model.ClaimInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return f.change(ctx, id, expected, func(e *model.Element) error {
		if e.Assignee != "" && e.Assignee != in.Assignee {
			return model.NewError(model.ErrAlreadyClaimed, "element is claimed")
		}
		e.Assignee, e.Branch, e.Status = in.Assignee, in.Branch, model.StatusInProgress
		if in.Note != "" {
			e.Notes = append(e.Notes, model.Note{Author: in.Assignee, Text: in.Note})
		}
		return nil
	})
}

func (f *fakeProvider) Release(ctx context.Context, id string, in model.ReleaseInput, expected *model.Revision) (model.Element, model.Revision, error) {
	f.lastRelease = in
	return f.change(ctx, id, expected, func(e *model.Element) error {
		e.Assignee, e.Branch, e.Status = "", "", in.Status
		if e.Status == "" {
			e.Status = model.StatusOpen
		}
		return nil
	})
}

func (f *fakeProvider) AddNote(ctx context.Context, id, author, text string, expected *model.Revision) (model.Element, model.Revision, error) {
	return f.change(ctx, id, expected, func(e *model.Element) error {
		if f.noteErr != nil {
			return f.noteErr
		}
		e.Notes = append(e.Notes, model.Note{Author: author, Text: text})
		return nil
	})
}

func (f *fakeProvider) ChecklistOp(ctx context.Context, id string, action model.ChecklistAction, expected *model.Revision) (model.Element, model.Revision, error) {
	return f.change(ctx, id, expected, func(e *model.Element) error {
		if action.Op == "add" {
			e.Checklist = append(e.Checklist, model.ChecklistItem{Text: action.Text})
			return nil
		}
		i := action.Index - 1
		switch action.Op {
		case "done", "undo":
			e.Checklist[i].Done = action.Op == "done"
		case "rm":
			e.Checklist = slices.Delete(e.Checklist, i, i+1)
		}
		return nil
	})
}

func (f *fakeProvider) AttachResource(ctx context.Context, id string, in model.ResourceInput, content io.Reader, expected *model.Revision) (model.Resource, model.Revision, error) {
	res := model.Resource{Name: in.Name, Kind: in.Kind, Description: in.Description, URI: in.URI}
	_, revision, err := f.change(ctx, id, expected, func(e *model.Element) error {
		if content != nil {
			data, err := io.ReadAll(content)
			if err != nil {
				return err
			}
			res.Size = int64(len(data))
			f.blobs[id+"/"+in.Name] = data
		}
		e.Resources = append(e.Resources, res)
		return nil
	})
	return res, revision, err
}

func (f *fakeProvider) ListResources(ctx context.Context, id string) ([]model.Resource, model.Revision, error) {
	element, revision, err := f.Get(ctx, id)
	return element.Resources, revision, err
}

func (f *fakeProvider) ReadResource(ctx context.Context, id, name string) (model.Resource, io.ReadCloser, error) {
	element, _, err := f.Get(ctx, id)
	if err != nil {
		return model.Resource{}, nil, err
	}
	for _, res := range element.Resources {
		if res.Name == name {
			var reader io.ReadCloser
			if res.Kind == model.ResourceKindLink {
				reader = io.NopCloser(strings.NewReader(res.URI))
			} else if data, ok := f.blobs[id+"/"+name]; ok {
				reader = io.NopCloser(bytes.NewReader(data))
			}
			return res, reader, nil
		}
	}
	return model.Resource{}, nil, model.NewError(model.ErrNotFound, "resource missing")
}

func (f *fakeProvider) RemoveResource(ctx context.Context, id, name string, expected *model.Revision) (model.Revision, error) {
	_, revision, err := f.change(ctx, id, expected, func(e *model.Element) error {
		e.Resources = slices.DeleteFunc(e.Resources, func(res model.Resource) bool { return res.Name == name })
		delete(f.blobs, id+"/"+name)
		return nil
	})
	return revision, err
}

func (f *fakeProvider) Plan(_ context.Context, opts model.PlanOptions) (model.Plan, model.Revision, error) {
	f.lastPlan = opts
	plan := model.Plan{
		ScopeID: opts.ScopeID, Active: opts.Active, Usable: !f.badPlan, TotalElements: 2, TotalPhases: 2,
		Phases: []model.PlanPhase{
			{Phase: 1, Elements: []model.Element{f.entries["TASK-001"]}},
			{Phase: 2, Elements: []model.Element{f.entries["TASK-002"]}},
		},
		CriticalPath: []string{"TASK-001", "TASK-002"},
	}
	if f.badPlan {
		plan.Cycles = []model.Cycle{{Chain: []string{"TASK-001", "TASK-002", "TASK-001"}}}
		plan.Problems = []model.Problem{{ElementID: "TASK-002", Reason: "cycle"}}
	}
	return plan, f.revision, nil
}

func (f *fakeProvider) Frontier(_ context.Context, opts model.FrontierOptions) ([]model.FrontierItem, model.Revision, error) {
	f.lastFront = opts
	return []model.FrontierItem{{Element: f.entries["TASK-001"], OnCriticalPath: true, BlocksCount: 1}}, f.revision, nil
}

func (f *fakeProvider) Diagnose(context.Context) (model.DiagnoseReport, error) {
	report := model.DiagnoseReport{Healthy: !f.unhealthy, Revision: f.revision}
	if f.unhealthy {
		report.Problems = []model.Problem{{ElementID: "TASK-001", TargetID: "TASK-003", Reason: "missing blocker"}}
	}
	return report, nil
}

func (f *fakeProvider) Export(context.Context) (model.Snapshot, error) {
	return model.Snapshot{
		Project: "product", SchemaVersion: model.SchemaVersion, Revision: f.revision,
		Elements: slices.Collect(maps.Values(f.entries)), Blobs: f.blobs,
	}, nil
}

func (f *fakeProvider) Import(_ context.Context, snapshot model.Snapshot, expected *model.Revision) (model.Revision, error) {
	if err := f.guard(expected); err != nil {
		return f.revision, err
	}
	clear(f.entries)
	for _, element := range snapshot.Elements {
		f.entries[element.ID] = element
	}
	f.blobs = snapshot.Blobs
	return f.advance(), nil
}

func (f *fakeProvider) Close() error {
	f.closes++
	return f.closeErr
}

func (f *fakeProvider) ServerVersion(context.Context) (model.ServerVersion, error) {
	return model.ServerVersion{Product: "swarma-board-server", Commit: "remote-commit", APIVersion: "v1"}, nil
}

func (f *fakeProvider) ListProjects(context.Context) ([]string, error) {
	return slices.Sorted(maps.Keys(f.projects)), nil
}

func (f *fakeProvider) CreateProject(_ context.Context, project string) error {
	if f.projects[project] {
		return model.NewError(model.ErrAlreadyExists, "project already exists")
	}
	f.projects[project] = true
	return nil
}

type fixture struct {
	t     *testing.T
	fake  *fakeProvider
	opts  Options
	env   map[string]string
	in    string
	local string
	init  [2]string
	open  [3]string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, env: map[string]string{}, fake: &fakeProvider{
		revision: 7, entries: map[string]model.Element{}, blobs: map[string][]byte{}, projects: map[string]bool{},
	}}
	f.opts = Options{
		Commit: "client-commit", CWD: t.TempDir(),
		Env: func(name string) string { return f.env[name] },
		Discover: func(cwd string) (Discovery, error) {
			equal(t, cwd, f.opts.CWD)
			return Discovery{Store: filepath.Join(cwd, ".swarma-board"), Project: "product"}, nil
		},
		OpenLocal: func(dir string) (model.DataProvider, error) {
			f.local = dir
			return f.fake, nil
		},
		InitLocal: func(dir, project string) (model.DataProvider, error) {
			f.init = [2]string{dir, project}
			return f.fake, nil
		},
		OpenRemote: func(endpoint, project, token string) (RemoteProvider, error) {
			f.open = [3]string{endpoint, project, token}
			return f.fake, nil
		},
	}
	return f
}

func (f *fixture) run(wantCode int, args ...string) (out, stderr string) {
	f.t.Helper()
	var stdout, errout bytes.Buffer
	opts := f.opts
	opts.In, opts.Out, opts.Err = strings.NewReader(f.in), &stdout, &errout
	if code := Run(context.Background(), args, opts); code != wantCode {
		f.t.Fatalf("Run(%q) = %d, want %d\nstdout: %s\nstderr: %s", args, code, wantCode, &stdout, &errout)
	}
	if wantCode == 0 && errout.Len() > 0 {
		f.t.Fatalf("Run(%q) wrote stderr: %s", args, &errout)
	}
	return stdout.String(), errout.String()
}

func equal[T any](t *testing.T, got, want T) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func contains(t *testing.T, text string, substrings ...string) {
	t.Helper()
	for _, substring := range substrings {
		if !strings.Contains(text, substring) {
			t.Fatalf("%q does not contain %q", text, substring)
		}
	}
}

func decode[T any](t *testing.T, raw string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		t.Fatalf("decode %q: %v", raw, err)
	}
	return value
}

func TestTargetsAndGlobalFlags(t *testing.T) {
	f := newFixture(t)
	out, _ := f.run(0, "--json", "info")
	equal(t, decode[model.BoardInfo](t, out).Revision, model.Revision(7))
	equal(t, f.local, filepath.Join(f.opts.CWD, ".swarma-board"))

	f.env["SWARMA_BOARD_STORE"] = "https://127.0.0.1:8642"
	f.env["SWARMA_BOARD_PROJECT"] = "from-env"
	f.env["SWARMA_BOARD_TOKEN"] = "env-token"
	f.opts.Discover = func(cwd string) (Discovery, error) {
		t.Fatalf("unexpected discovery: %s", cwd)
		return Discovery{}, nil
	}
	f.run(0, "info", "--json")
	equal(t, f.open, [3]string{"https://127.0.0.1:8642", "from-env", "env-token"})
	f.run(0, "--project", "from-flag", "info", "--token=", "--store=unix:///tmp/board.sock")
	equal(t, f.open, [3]string{"unix:///tmp/board.sock", "from-flag", ""})
	f.run(0, "info", "--store", "relative-board")
	equal(t, f.local, filepath.Join(f.opts.CWD, "relative-board"))

	delete(f.env, "SWARMA_BOARD_STORE")
	delete(f.env, "SWARMA_BOARD_PROJECT")
	f.opts.CWD = filepath.Join(f.opts.CWD, "product", "backend", "internal")
	f.opts.Discover = func(cwd string) (Discovery, error) {
		equal(t, cwd, f.opts.CWD)
		return Discovery{Store: "http://127.0.0.1:8642", Project: "discovered"}, nil
	}
	f.run(0, "info")
	equal(t, f.open, [3]string{"http://127.0.0.1:8642", "discovered", "env-token"})
	f.env["SWARMA_BOARD_PROJECT"] = "from-env"
	f.run(0, "info")
	equal(t, f.open[1], "from-env")
	equal(t, f.fake.closes, 6)
}

func TestFlagValuesSeparatorAndHelp(t *testing.T) {
	f := newFixture(t)
	out, _ := f.run(0, "add", "--desc", "--json", "task", "--", "--token")
	contains(t, out, "TASK-001", "--token")
	equal(t, f.fake.lastCreate.Description, "--json")
	equal(t, f.fake.lastCreate.Title, "--token")
	out, _ = f.run(0, "note", "TASK-001", "--json=false", "--", "--json")
	contains(t, out, "TASK-001")
	equal(t, f.fake.entries["TASK-001"].Notes[0].Text, "--json")

	out, _ = f.run(0)
	contains(t, out, "Usage:", "frontier")
	out, _ = f.run(0, "-h", "resource", "get")
	contains(t, out, "resource get", "-o OUT_FILE")
	out, _ = f.run(0, "claim", "--help")
	contains(t, out, "--by WORKER")
	_, stderr := f.run(2, "add", "task", "title", "--not-a-flag", "--json")
	equal(t, decode[model.Error](t, stderr).Code, model.ErrInvalidRequest)
	_, stderr = f.run(2, "--json", "add", "--desc", "--", "task", "title")
	contains(t, decode[model.Error](t, stderr).Message, "--desc requires a value")
	_, stderr = f.run(2, "--if-match=wrong", "info")
	contains(t, stderr, "error [invalid_request]: invalid --if-match")
	_, stderr = f.run(2, "resource", "unknown", "--json")
	equal(t, decode[model.Error](t, stderr).Code, model.ErrInvalidRequest)
}

func TestInitAndVersion(t *testing.T) {
	f := newFixture(t)
	f.opts.CWD = filepath.Join(f.opts.CWD, "_Product Workspace!")
	f.opts.Discover = func(string) (Discovery, error) {
		t.Fatal("init and local version must not discover an existing board")
		return Discovery{}, nil
	}
	out, _ := f.run(0, "init", "--json")
	equal(t, f.init, [2]string{filepath.Join(f.opts.CWD, ".swarma-board"), "product-workspace"})
	equal(t, decode[Discovery](t, out).Project, "product-workspace")
	f.run(0, "--project", "chosen", "init", "--dir", "custom")
	equal(t, f.init, [2]string{filepath.Join(f.opts.CWD, "custom"), "chosen"})
	f.env["SWARMA_BOARD_PROJECT"] = "from-env"
	f.run(0, "--store", "local-store", "init")
	equal(t, f.init, [2]string{filepath.Join(f.opts.CWD, "local-store"), "from-env"})

	f.run(0, "init", "--store", "unix:///tmp/board.sock", "--project=remote", "--token", "flag-token")
	equal(t, f.open, [3]string{"unix:///tmp/board.sock", "remote", "flag-token"})
	equal(t, f.fake.projects["remote"], true)
	_, stderr := f.run(4, "--json", "init", "--store", "unix:///tmp/board.sock", "--project=remote")
	equal(t, decode[model.Error](t, stderr).Code, model.ErrAlreadyExists)
	out, _ = f.run(0, "version")
	contains(t, out, "swarma-board", "client-commit", "schema")
	delete(f.env, "SWARMA_BOARD_PROJECT")
	out, _ = f.run(0, "--json", "version", "--remote", "--store", "unix:///tmp/board.sock")
	equal(t, decode[model.ServerVersion](t, out).APIVersion, "v1")
	equal(t, f.open[1], "")
	equal(t, f.fake.closes, 6)
}

func TestElementCommands(t *testing.T) {
	f := newFixture(t)
	f.env["SWARMA_BOARD_AUTHOR"] = "worker-default"
	f.env["USER"] = "shell-worker"
	out, _ := f.run(0, "--if-match", "7", "add", "task", "Initial title", "--json", "--parent=STORY-001",
		"--desc", "details", "--ac", "shape", "--priority", "high", "--repo=backend", "--label", "API, docs",
		"--blocked-by", "BUG-001, TASK-002", "--check", "first", "--check", "second")
	equal(t, f.fake.lastCreate, model.CreateInput{
		Type: "task", Title: "Initial title", Description: "details", AcceptanceCriteria: "shape", ParentID: "STORY-001",
		Priority: "high", Repo: "backend", Labels: []string{"api", "docs"}, BlockedBy: []string{"BUG-001", "TASK-002"},
		Checklist: []string{"first", "second"},
	})
	equal(t, decode[model.Element](t, out).ID, "TASK-001")

	out, _ = f.run(0, "get", "TASK-001")
	contains(t, out, "TASK-001", "REVISION", "DESCRIPTION", "details", "CHECK", "first", "BUG-001,TASK-002")
	out, _ = f.run(0, "show", "--json", "TASK-001")
	equal(t, decode[model.Element](t, out).Priority, "high")

	out, _ = f.run(0, "ls", "--type", "task", "--status", "open", "--parent", "STORY-001", "--repo", "backend",
		"--assignee", "worker-1", "--label", "api", "--blocked", "--search", "needle")
	contains(t, out, "ID", "PRIORITY", "ASSIGNEE", "backend", "Initial title")
	blocked := true
	equal(t, f.fake.lastFilter, model.ListFilter{
		Type: "task", Status: "open", ParentID: "STORY-001", Repo: "backend", Assignee: "worker-1",
		Label: "api", Search: "needle", Blocked: &blocked,
	})
	out, _ = f.run(0, "--json", "list", "--unblocked")
	equal(t, *f.fake.lastFilter.Blocked, false)
	equal(t, len(decode[struct{ Elements []model.Element }](t, out).Elements), 1)

	f.run(0, "update", "TASK-001", "--title", "Improved", "--desc=", "--ac", "new shape", "--status", "blocked",
		"--priority", "critical", "--parent=", "--repo", "frontend", "--assignee", "worker-1", "--branch", "feat/update",
		"--commit", "123abcd", "--add-label", "ux, Critical", "--rm-label", "docs", "--if-match", `"rev-8"`)
	equal(t, f.fake.entries["TASK-001"], model.Element{
		ID: "TASK-001", Type: "task", Title: "Improved", AcceptanceCriteria: "new shape", Status: "blocked",
		Priority: "critical", Repo: "frontend", Assignee: "worker-1", Branch: "feat/update", CommitSHA: "123abcd",
		Labels: []string{"api", "critical", "ux"}, BlockedBy: []string{"BUG-001", "TASK-002"},
		Checklist: []model.ChecklistItem{{Text: "first"}, {Text: "second"}},
	})

	f.run(0, "link", "TASK-001", "--blocked-by=TASK-003")
	equal(t, f.fake.entries["TASK-001"].BlockedBy, []string{"BUG-001", "TASK-002", "TASK-003"})
	f.run(0, "unlink", "--blocked-by", "TASK-003", "TASK-001")
	equal(t, f.fake.entries["TASK-001"].BlockedBy, []string{"BUG-001", "TASK-002"})
	f.run(0, "claim", "--by", "worker-1", "TASK-001", "--branch=feat/claim", "--note", "starting")
	equal(t, f.fake.entries["TASK-001"].Branch, "feat/claim")
	_, stderr := f.run(4, "claim", "TASK-001", "--by", "worker-2", "--json")
	equal(t, decode[model.Error](t, stderr).Code, model.ErrAlreadyClaimed)
	f.run(0, "release", "TASK-001", "--by", "worker-1", "--status", "blocked", "--note", "paused")
	equal(t, f.fake.lastRelease, model.ReleaseInput{Assignee: "worker-1", Status: "blocked", Note: "paused"})
	f.run(0, "release", "TASK-001")
	equal(t, f.fake.entries["TASK-001"].Status, "open")

	outNote, _ := f.run(0, "note", "TASK-001", "flag author", "--author", "explicit-worker")
	contains(t, outNote, "NOTE")
	contains(t, outNote, "flag author")
	f.run(0, "note", "TASK-001", "environment author")
	outStatus, _ := f.run(0, "status", "TASK-001", "review", "--commit=abc123", "--note", "ready")
	contains(t, outStatus, "COMMIT")
	contains(t, outStatus, "abc123")
	contains(t, outStatus, "NOTE")
	contains(t, outStatus, "ready")
	delete(f.env, "SWARMA_BOARD_AUTHOR")
	f.run(0, "note", "TASK-001", "shell author")
	equal(t, f.fake.entries["TASK-001"].Notes, []model.Note{
		{Author: "worker-1", Text: "starting"}, {Author: "explicit-worker", Text: "flag author"},
		{Author: "worker-default", Text: "environment author"}, {Author: "worker-default", Text: "ready"},
		{Author: "shell-worker", Text: "shell author"},
	})
	f.run(0, "status", "TASK-001", "done", "--commit", "abcdef0")
	equal(t, f.fake.entries["TASK-001"].CommitSHA, "abcdef0")
	equal(t, len(f.fake.entries["TASK-001"].Notes), 5)

	f.run(0, "check", "TASK-001", "add", "last check")
	outCheck, _ := f.run(0, "check", "TASK-001", "done", "3")
	contains(t, outCheck, "CHECK")
	contains(t, outCheck, "[x] last check")
	equal(t, f.fake.entries["TASK-001"].Checklist[2], model.ChecklistItem{Text: "last check", Done: true})
	f.run(0, "check", "TASK-001", "undo", "3")
	equal(t, f.fake.entries["TASK-001"].Checklist[2].Done, false)
	f.run(0, "check", "TASK-001", "rm", "3")
	equal(t, len(f.fake.entries["TASK-001"].Checklist), 2)

	f.run(0, "rm", "--json", "TASK-001")
	f.run(4, "show", "TASK-001")
}

func TestResourcesAndSnapshots(t *testing.T) {
	f := newFixture(t)
	f.run(0, "add", "task", "Attach files")
	binary := []byte{0, 255, '\n'}
	source := filepath.Join(f.opts.CWD, "payload.bin")
	if err := os.WriteFile(source, binary, 0600); err != nil {
		t.Fatal(err)
	}
	out, _ := f.run(0, "resource", "add", "TASK-001", "payload.bin", "--desc", "file bytes", "--json")
	equal(t, decode[model.Resource](t, out).Name, "payload.bin")
	f.run(0, "resource", "add", "TASK-001", "--name", "docs/inline.txt", "--content", "--json")
	f.in = "stdin bytes"
	f.run(0, "resource", "--json", "add", "TASK-001", "--stdin", "--name", "stdin.txt")
	f.run(0, "resource", "add", "TASK-001", "--name", "empty", "--content=")
	out, _ = f.run(0, "resource", "link", "--json", "TASK-001", "https://127.0.0.1/spec/API%20Contract.md?rev=1")
	equal(t, decode[model.Resource](t, out).Name, "API-Contract.md")
	f.run(0, "resource", "link", "TASK-001", "frontend/README.md", "--name", "overview", "--desc", "overview link")
	out, _ = f.run(0, "resource", "list", "TASK-001")
	contains(t, out, "payload.bin", "API-Contract.md", "overview link", "file bytes", "docs/inline.txt")

	out, _ = f.run(0, "resource", "get", "TASK-001", "payload.bin", "--json")
	equal(t, []byte(out), binary)
	out, _ = f.run(0, "resource", "get", "TASK-001", "docs/inline.txt", "-o", "-")
	equal(t, out, "--json")
	out, _ = f.run(0, "resource", "get", "TASK-001", "stdin.txt", "-o", "copy.txt", "--json")
	equal(t, decode[struct{ File string }](t, out).File, "copy.txt")
	copied, err := os.ReadFile(filepath.Join(f.opts.CWD, "copy.txt"))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, string(copied), "stdin bytes")
	out, _ = f.run(0, "resource", "get", "TASK-001", "API-Contract.md")
	equal(t, out, "https://127.0.0.1/spec/API%20Contract.md?rev=1")

	out, _ = f.run(0, "export", "-")
	snapshot := decode[model.Snapshot](t, out)
	equal(t, snapshot.Blobs["TASK-001/payload.bin"], binary)
	f.run(0, "export", "snapshot.json", "--json")
	f.run(0, "resource", "rm", "TASK-001", "payload.bin")
	f.run(4, "resource", "get", "TASK-001", "payload.bin")

	f.in = out
	f.run(0, "--if-match", fmt.Sprint(f.fake.revision), "import", "-")
	out, _ = f.run(0, "resource", "get", "TASK-001", "payload.bin")
	equal(t, []byte(out), binary)
	f.run(0, "import", "snapshot.json")
	f.in = "{} {}"
	f.run(2, "import", "-")
	f.in = "null"
	f.run(2, "import", "-")
	_, stderr := f.run(2, "resource", "add", "TASK-001", "--name", "../escape", "--content", "test", "--json")
	equal(t, decode[model.Error](t, stderr).Code, model.ErrInvalidResource)
	f.run(2, "resource", "add", "TASK-001", "payload.bin", "--stdin")
}

func TestPlanningAndDiagnostics(t *testing.T) {
	f := newFixture(t)
	f.run(0, "add", "task", "Backend contract", "--repo=backend")
	f.run(0, "add", "task", "Frontend integration", "--repo=frontend")
	out, _ := f.run(0, "frontier", "--all", "--type", "task", "--repo", "backend")
	equal(t, f.fake.lastFront, model.FrontierOptions{IncludeAssigned: true, Type: "task", Repo: "backend"})
	contains(t, out, "TASK-001", "CRITICAL", "UNLOCKS", "Backend contract")

	out, _ = f.run(0, "plan", "EPIC-001", "--active", "--json", "--phase", "2")
	equal(t, f.fake.lastPlan, model.PlanOptions{ScopeID: "EPIC-001", Active: true})
	plan := decode[model.Plan](t, out)
	equal(t, plan.TotalPhases, 2)
	equal(t, len(plan.Phases), 1)
	equal(t, plan.Phases[0].Phase, 2)
	out, _ = f.run(0, "plan")
	contains(t, out, "PHASE 1", "PHASE 2", "TASK-001 -> TASK-002")
	out, _ = f.run(0, "plan", "--critical-path", "--json")
	equal(t, len(decode[model.Plan](t, out).Phases), 0)
	out, _ = f.run(0, "diagnose", "--json")
	equal(t, decode[model.DiagnoseReport](t, out).Healthy, true)

	f.fake.badPlan, f.fake.unhealthy = true, true
	out, stderr := f.run(1, "plan", "--json", "--critical-path")
	plan = decode[model.Plan](t, out)
	equal(t, plan.Usable, false)
	equal(t, plan.Cycles[0].Chain, []string{"TASK-001", "TASK-002", "TASK-001"})
	equal(t, decode[model.Error](t, stderr).Code, model.ErrUnusablePlan)
	out, stderr = f.run(1, "plan", "--phase", "2")
	contains(t, out, "USABLE", "false", "PROBLEM", "CYCLE")
	contains(t, stderr, "error [unusable_plan]:")
	out, stderr = f.run(1, "diagnose")
	contains(t, out, "HEALTHY", "false", "missing blocker")
	contains(t, stderr, "error [storage_error]:")
}

func TestErrorExitCodesAndPartialStatus(t *testing.T) {
	f := newFixture(t)
	tests := []struct {
		code string
		exit int
	}{
		{model.ErrTransportError, 1}, {model.ErrInvalidParent, 2}, {model.ErrUnauthorized, 3},
		{model.ErrForbidden, 3}, {model.ErrBlocked, 4}, {model.ErrRevisionConflict, 4},
	}
	for _, test := range tests {
		t.Run(test.code, func(t *testing.T) {
			f.fake.infoErr = model.ErrorWithDetails(test.code, "provider error", map[string]any{"id": "TASK-001"})
			out, stderr := f.run(test.exit, "info", "--json")
			equal(t, out, "")
			e := decode[model.Error](t, stderr)
			equal(t, e.Code, test.code)
			equal(t, e.Message, "provider error")
			equal(t, e.Details["id"], any("TASK-001"))
		})
	}
	f.fake.infoErr = nil
	f.run(0, "add", "task", "Revision guard", "--if-match=rev-7")
	f.run(4, "status", "TASK-001", "review", "--if-match=7", "--note", "not applied")
	equal(t, f.fake.entries["TASK-001"].Status, "open")
	equal(t, len(f.fake.entries["TASK-001"].Notes), 0)
	// Atomic status + note applies both in a single revision bump (8 -> 9).
	f.run(0, "status", "TASK-001", "review", "--if-match=8", "--note", "atomic ready")
	equal(t, f.fake.entries["TASK-001"].Status, "review")
	equal(t, len(f.fake.entries["TASK-001"].Notes), 1)
	equal(t, f.fake.revision, model.Revision(9))

	f.fake.closeErr = errors.New("close failed")
	_, stderr := f.run(1, "info")
	contains(t, stderr, "error [storage_error]: close board: close failed")
}

func TestUsageErrors(t *testing.T) {
	f := newFixture(t)
	for _, args := range [][]string{
		{"add", "unsupported", "title"}, {"add", "task"}, {"add", "task", "title", "--priority", "urgent"},
		{"show"}, {"list", "--blocked", "--unblocked"}, {"list", "--status", "unsupported"}, {"update", "TASK-001", "--status="},
		{"status", "TASK-001", "unsupported"}, {"claim", "TASK-001"}, {"release", "TASK-001", "--status", "done"},
		{"link", "TASK-001"}, {"unlink", "TASK-001"}, {"note", "TASK-001", ""},
		{"check", "TASK-001", "done", "0"}, {"check", "TASK-001", "reset", "1"}, {"plan", "--phase", "0"},
		{"resource"}, {"resource", "link", "TASK-001", "../outside"}, {"import"}, {"export", "a", "b"},
		{"version", "--remote"}, {"init", "--project", "invalid/id"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			out, stderr := f.run(2, args...)
			equal(t, out, "")
			contains(t, stderr, "error [")
		})
	}
}
