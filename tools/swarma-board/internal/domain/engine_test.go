package domain

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/relux-works/swarma-board/internal/model"
)

// A basic backend without transactional blob extensions exercises the public
// storage contract, including callback rollback and failed metadata commits.
type memory struct {
	state      model.BoardState
	blobs      map[string][]byte
	failCommit bool
}

func (m *memory) Mode() string   { return "memory" }
func (m *memory) Target() string { return "fixture" }
func (m *memory) Close() error   { return nil }
func (m *memory) Load(context.Context) (model.BoardState, error) {
	var s model.BoardState
	data, err := json.Marshal(m.state)
	if err == nil {
		err = json.Unmarshal(data, &s)
	}
	return s, err
}

func (m *memory) Update(ctx context.Context, expected *model.Revision, fn func(*model.BoardState) error) (model.Revision, error) {
	s, err := m.Load(ctx)
	if err != nil {
		return 0, err
	}
	if expected != nil && *expected != s.Revision {
		return s.Revision, model.NewError(model.ErrRevisionConflict, "stale")
	}
	if err := fn(&s); err != nil {
		return s.Revision, err
	}
	if m.failCommit {
		return s.Revision, errors.New("commit failed")
	}
	s.Revision++
	m.state = s
	return s.Revision, nil
}

func (m *memory) WriteBlob(_ context.Context, id, name string, data []byte) error {
	m.blobs[id+"/"+name] = bytes.Clone(data)
	return nil
}

func (m *memory) ReadBlob(_ context.Context, id, name string) (io.ReadCloser, error) {
	b, ok := m.blobs[id+"/"+name]
	if !ok {
		return nil, missing(name)
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (m *memory) HasBlob(_ context.Context, id, name string) (bool, error) {
	_, ok := m.blobs[id+"/"+name]
	return ok, nil
}

func (m *memory) DeleteBlob(_ context.Context, id, name string) error {
	delete(m.blobs, id+"/"+name)
	return nil
}

func fixture() (*Engine, *memory) {
	m := &memory{state: model.BoardState{Project: "fixture", SchemaVersion: model.SchemaVersion}, blobs: map[string][]byte{}}
	now := time.Date(2025, 1, 2, 3, 4, 5, 0, time.FixedZone("test", 3600))
	return NewEngine(m, func() time.Time { return now }), m
}

func code(t *testing.T, err error, want string) *model.Error {
	t.Helper()
	e, ok := model.AsError(err)
	if !ok || e.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
	return e
}

func clean(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func create(t *testing.T, e *Engine, typ string, parent string, blockers ...string) model.Element {
	t.Helper()
	el, _, err := e.Create(t.Context(), model.CreateInput{Type: typ, Title: "item", ParentID: parent, BlockedBy: blockers}, nil)
	clean(t, err)
	return el
}

func ptr[T any](v T) *T { return &v }

func TestHierarchyEdgesAndPatches(t *testing.T) {
	e, m := fixture()
	ctx := t.Context()
	ep := create(t, e, "epic", "")
	st := create(t, e, "story", strings.ToLower(ep.ID))
	task := create(t, e, "task", st.ID)
	bug, rev, err := e.Create(ctx, model.CreateInput{Type: "bug", Title: "defect", Description: "initial", AcceptanceCriteria: "check", ParentID: ep.ID, BlockedBy: []string{"task-001", "TASK-001"}, Priority: "critical", Repo: "lib", Labels: []string{" urgent ", "URGENT"}, Checklist: []string{"inspect"}}, nil)
	clean(t, err)
	if ep.ID != "EPIC-001" || st.ID != "STORY-001" || task.ID != "TASK-001" || bug.ID != "BUG-001" ||
		task.Priority != "medium" || !slices.Equal(bug.BlockedBy, []string{task.ID}) ||
		bug.Checklist[0].Text != "inspect" || bug.Priority != "critical" || bug.Repo != "lib" {
		t.Fatal(bug)
	}
	for _, in := range []model.CreateInput{{Type: "epic", ParentID: ep.ID}, {Type: "story", ParentID: task.ID}, {Type: "task", ParentID: bug.ID}, {Type: "bug", ParentID: "EPIC-404"}} {
		in.Title = "item"
		_, _, err = e.Create(ctx, in, nil)
		code(t, err, model.ErrInvalidParent)
	}
	_, _, err = e.Create(ctx, model.CreateInput{Type: "task", Title: "new", BlockedBy: []string{"bug-404"}}, nil)
	code(t, err, model.ErrNotFound)
	_, _, err = e.Create(ctx, model.CreateInput{Type: "task", Title: "new", BlockedBy: []string{"task-002"}}, nil)
	code(t, err, model.ErrDependencyCycle)
	for _, pair := range [][2]string{{ep.ID, task.ID}, {task.ID, ep.ID}} {
		_, _, err = e.Link(ctx, pair[0], pair[1], nil)
		code(t, err, model.ErrDependencyConflict)
	}
	_, _, err = e.Link(ctx, task.ID, bug.ID, nil)
	code(t, err, model.ErrDependencyCycle)
	_, _, err = e.Link(ctx, task.ID, task.ID, nil)
	code(t, err, model.ErrDependencyCycle)
	_, _, err = e.Link(ctx, task.ID, "absent", nil)
	code(t, err, model.ErrNotFound)
	for _, status := range []string{"in_progress", "review", "done"} {
		_, _, err = e.Update(ctx, bug.ID, model.UpdatePatch{Status: &status}, nil)
		code(t, err, model.ErrBlocked)
	}
	if m.state.Revision != rev {
		t.Fatal("failed mutations advanced revision")
	}
	_, err = e.Delete(ctx, "STORY-001", nil)
	if !strings.Contains(code(t, err, model.ErrDependencyConflict).Message, task.ID) {
		t.Fatal(err)
	}
	_, err = e.Delete(ctx, task.ID, nil)
	if !strings.Contains(code(t, err, model.ErrDependencyConflict).Message, bug.ID) {
		t.Fatal(err)
	}
	patch := model.UpdatePatch{Title: ptr("revised"), Description: ptr("description"), AcceptanceCriteria: ptr("criteria"), Repo: ptr("app"), Priority: ptr("low"), Assignee: ptr("worker"), Branch: ptr("fix"), CommitSHA: ptr("abc"), ParentID: ptr("story-001"), AddLabels: []string{" next "}, RemoveLabels: []string{"Urgent"}}
	bug, _, err = e.Update(ctx, "bug-001", patch, &rev)
	clean(t, err)
	if bug.Title != "revised" || bug.Description != "description" || bug.AcceptanceCriteria != "criteria" ||
		bug.Repo != "app" || bug.Priority != "low" || bug.Assignee != "worker" || bug.Branch != "fix" || bug.CommitSHA != "abc" ||
		bug.ParentID != st.ID || !slices.Equal(bug.Labels, []string{"next"}) {
		t.Fatal(bug)
	}
	found, _, err := e.List(ctx, model.ListFilter{Type: "bug", Status: "open", ParentID: "story-001", Repo: "app", Assignee: "worker", Label: "NEXT", Search: "CRITERIA", Blocked: ptr(true)})
	clean(t, err)
	if len(found) != 1 || found[0].ID != bug.ID {
		t.Fatal(found)
	}
	info, err := e.Info(ctx)
	clean(t, err)
	if info.TotalElements != 4 || info.ByType["bug"] != 1 || info.ByStatus["open"] != 4 || info.Project != "fixture" || info.Mode != "memory" {
		t.Fatal(info)
	}
	_, _, err = e.Update(ctx, task.ID, model.UpdatePatch{Status: ptr("done")}, nil)
	clean(t, err)
	_, _, err = e.Update(ctx, bug.ID, model.UpdatePatch{Status: ptr("review")}, nil)
	clean(t, err)
	_, _, err = e.Unlink(ctx, "bug-001", "task-001", nil)
	clean(t, err)
	_, err = e.Delete(ctx, "task-001", nil)
	clean(t, err)
	if next := create(t, e, "task", ""); next.ID != "TASK-002" {
		t.Fatal(next)
	}
	standalone := create(t, e, "story", "")
	_, _, err = e.Link(ctx, st.ID, standalone.ID, nil)
	clean(t, err)
	_, _, err = e.Update(ctx, ep.ID, model.UpdatePatch{ParentID: &st.ID}, nil)
	code(t, err, model.ErrInvalidParent)
	_, _, err = e.Link(ctx, ep.ID, standalone.ID, nil)
	clean(t, err)
	_, _, err = e.Update(ctx, standalone.ID, model.UpdatePatch{ParentID: &ep.ID}, nil)
	code(t, err, model.ErrDependencyConflict)
}

func TestClaimReleaseNotesAndChecklist(t *testing.T) {
	e, _ := fixture()
	ctx := t.Context()
	dep := create(t, e, "task", "")
	task := create(t, e, "task", "", dep.ID)
	_, _, err := e.Claim(ctx, task.ID, model.ClaimInput{}, nil)
	code(t, err, model.ErrInvalidRequest)
	_, _, err = e.Claim(ctx, task.ID, model.ClaimInput{Assignee: "first"}, nil)
	code(t, err, model.ErrBlocked)
	_, _, err = e.Update(ctx, dep.ID, model.UpdatePatch{Status: ptr("done")}, nil)
	clean(t, err)
	_, _, err = e.Claim(ctx, dep.ID, model.ClaimInput{Assignee: "first"}, nil)
	code(t, err, model.ErrDependencyConflict)
	task, _, err = e.Claim(ctx, "task-002", model.ClaimInput{Assignee: "first", Branch: "work", Note: "starting"}, nil)
	clean(t, err)
	if task.Status != "in_progress" || task.Branch != "work" || task.Assignee != "first" ||
		task.Notes[0].Author != "first" || task.Notes[0].CreatedAt.Location() != time.UTC {
		t.Fatal(task)
	}
	_, _, err = e.Claim(ctx, task.ID, model.ClaimInput{Assignee: "second"}, nil)
	if code(t, err, model.ErrAlreadyClaimed).Details["current_assignee"] != "first" {
		t.Fatal(err)
	}
	_, _, err = e.Release(ctx, task.ID, model.ReleaseInput{Assignee: "second"}, nil)
	code(t, err, model.ErrAlreadyClaimed)
	_, _, err = e.Release(ctx, task.ID, model.ReleaseInput{Status: "done"}, nil)
	code(t, err, model.ErrInvalidRequest)
	task, _, err = e.Release(ctx, task.ID, model.ReleaseInput{Assignee: "first", Status: "blocked", Note: "paused"}, nil)
	clean(t, err)
	if task.Assignee != "" || task.Status != "blocked" || task.Notes[1].Text != "paused" {
		t.Fatal(task)
	}
	task, _, err = e.Claim(ctx, task.ID, model.ClaimInput{Assignee: "second"}, nil)
	clean(t, err)
	if task.Status != "in_progress" {
		t.Fatal(task)
	}
	task, _, err = e.Release(ctx, task.ID, model.ReleaseInput{}, nil)
	clean(t, err)
	if task.Status != "open" || task.Assignee != "" {
		t.Fatal(task)
	}
	task, _, err = e.AddNote(ctx, task.ID, "worker", "detail", nil)
	clean(t, err)
	if n := task.Notes[2]; n.ID != "N-003" || n.Author != "worker" || n.Text != "detail" || n.CreatedAt.Hour() != 2 {
		t.Fatal(n)
	}
	for _, a := range []model.ChecklistAction{{Op: "done", Index: 1}, {Op: "undo", Index: -1}, {Op: "rm", Index: 0}, {Op: "add"}, {Op: "unknown"}} {
		_, _, err = e.ChecklistOp(ctx, task.ID, a, nil)
		code(t, err, model.ErrInvalidRequest)
	}
	for _, op := range []string{"add", "done", "undo", "rm"} {
		task, _, err = e.ChecklistOp(ctx, task.ID, model.ChecklistAction{Op: op, Text: "check", Index: 1}, nil)
		clean(t, err)
		if op == "rm" {
			if len(task.Checklist) != 0 {
				t.Fatal(task)
			}
		} else if task.Checklist[0].Done != (op == "done") {
			t.Fatal(task)
		}
	}
}

func TestPlanScopeAndFrontier(t *testing.T) {
	e, _ := fixture()
	ctx := t.Context()
	ep := create(t, e, "epic", "")
	st := create(t, e, "story", ep.ID)
	a := create(t, e, "task", st.ID)
	b := create(t, e, "task", st.ID)
	last := create(t, e, "bug", "", b.ID, a.ID)
	leaf := create(t, e, "story", "")
	_, _, err := e.Update(ctx, leaf.ID, model.UpdatePatch{Priority: ptr("critical")}, nil)
	clean(t, err)
	p, _, err := e.Plan(ctx, model.PlanOptions{})
	clean(t, err)
	if !p.Usable || p.TotalElements != 4 || p.TotalPhases != 2 || !slices.Equal(p.CriticalPath, []string{a.ID, last.ID}) ||
		len(p.Phases[1].Elements) != 1 || p.Phases[1].Elements[0].ID != last.ID {
		t.Fatal(p)
	}
	for _, phase := range p.Phases {
		var ids []string
		for _, el := range phase.Elements {
			ids = append(ids, el.ID)
		}
		if !slices.IsSorted(ids) {
			t.Fatal(phase)
		}
	}
	items, _, err := e.Frontier(ctx, model.FrontierOptions{})
	clean(t, err)
	if len(items) != 3 || items[0].Element.ID != leaf.ID || items[1].Element.ID != a.ID || !items[1].OnCriticalPath ||
		items[1].BlocksCount != 1 || items[2].OnCriticalPath {
		t.Fatal(items)
	}
	p, _, err = e.Plan(ctx, model.PlanOptions{ScopeID: "task-001"})
	clean(t, err)
	if p.TotalElements != 3 || !p.Usable {
		t.Fatal(p)
	}
	p, _, err = e.Plan(ctx, model.PlanOptions{ScopeID: ep.ID})
	clean(t, err)
	if p.TotalElements != 2 {
		t.Fatal(p)
	}
	_, _, err = e.Link(ctx, a.ID, leaf.ID, nil)
	clean(t, err)
	_, _, err = e.Update(ctx, leaf.ID, model.UpdatePatch{Status: ptr("done")}, nil)
	clean(t, err)
	p, _, err = e.Plan(ctx, model.PlanOptions{ScopeID: st.ID, Active: true})
	clean(t, err)
	if p.Usable || !slices.Equal(p.Problems, []model.Problem{{ElementID: a.ID, TargetID: leaf.ID, Reason: "out_of_scope"}}) {
		t.Fatal(p)
	}
	_, _, err = e.Claim(ctx, a.ID, model.ClaimInput{Assignee: "worker"}, nil)
	clean(t, err)
	_, _, err = e.Update(ctx, a.ID, model.UpdatePatch{Repo: ptr("lib")}, nil)
	clean(t, err)
	for _, include := range []bool{false, true} {
		items, _, err = e.Frontier(ctx, model.FrontierOptions{Type: "task", Repo: "lib", IncludeAssigned: include})
		clean(t, err)
		if (len(items) == 1) != include {
			t.Fatal(items)
		}
	}
	p, _, err = e.Plan(ctx, model.PlanOptions{Active: true})
	clean(t, err)
	if p.TotalElements != 3 {
		t.Fatal(p)
	}
	// Completed blocker leaf.ID must be filtered from active plan BlockedBy.
	for _, el := range p.Phases[0].Elements {
		if el.ID == a.ID && len(el.BlockedBy) != 0 {
			t.Fatalf("expected satisfied blocker omitted in active plan: %+v", el.BlockedBy)
		}
	}
	_, _, err = e.Plan(ctx, model.PlanOptions{ScopeID: "missing"})
	code(t, err, model.ErrNotFound)
}

func TestFullGraphDiagnostics(t *testing.T) {
	e, m := fixture()
	ctx := t.Context()
	for i := 0; i < 5; i++ {
		create(t, e, "task", "")
	}
	els := m.state.Elements
	els[0].BlockedBy = []string{els[1].ID}
	els[1].BlockedBy = []string{els[0].ID, els[2].ID}
	els[2].BlockedBy = []string{els[1].ID}
	els[0].Status = "in_progress"
	els[2].Status = "cancelled"
	els[1].Status = "done"
	els[3].ParentID = "TASK-404"
	els[3].BlockedBy = []string{"task-404"}
	els[3].Resources = []model.Resource{{Name: "lost", Kind: "file"}}
	els[4].BlockedBy = []string{els[4].ID}
	report, err := e.Diagnose(ctx)
	clean(t, err)
	if report.Healthy || len(report.Cycles) != 2 || len(report.Cycles[0].Edges) != 4 ||
		!slices.Equal(report.Cycles[0].Members, []string{els[0].ID, els[1].ID, els[2].ID}) ||
		!slices.Equal(report.Cycles[1].Chain, []string{els[4].ID, els[4].ID}) || len(report.Warnings) != 1 {
		t.Fatal(report)
	}
	for _, r := range []string{"dangling", "cancelled_blocker", "done_with_active_blocker", "invalid_parent", "missing_blob"} {
		if !slices.ContainsFunc(report.Problems, func(p model.Problem) bool { return p.Reason == r }) {
			t.Fatal(report)
		}
	}
	p, _, err := e.Plan(ctx, model.PlanOptions{ScopeID: els[3].ID, Active: true})
	clean(t, err)
	if len(p.Cycles) != 2 || p.Usable || len(p.Problems) != 1 || p.Problems[0].Reason != "dangling" {
		t.Fatal(p)
	}
	m.state.Elements = els[:1]
	m.state.Elements[0].BlockedBy = nil
	report, err = e.Diagnose(ctx)
	clean(t, err)
	if !report.Healthy || len(report.Warnings) != 1 {
		t.Fatal(report)
	}
}

func TestResourcesImportExportRollback(t *testing.T) {
	e, m := fixture()
	ctx := t.Context()
	task := create(t, e, "task", "")
	file := model.ResourceInput{Kind: "file", Name: "docs/proof"}
	r, rev, err := e.AttachResource(ctx, "task-001", file, strings.NewReader("abc"), nil)
	clean(t, err)
	if r.Size != 3 || r.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatal(r)
	}
	_, _, err = e.AttachResource(ctx, task.ID, file, bytes.NewReader(make([]byte, model.MaxResourceBytes+1)), nil)
	code(t, err, model.ErrPayloadTooLarge)
	for _, in := range []model.ResourceInput{{Name: "../escape", Kind: "file"}, {Name: "bad", Kind: "link", URI: "../escape"}, {Name: "bad", Kind: "unknown"}} {
		_, _, err = e.AttachResource(ctx, task.ID, in, nil, nil)
		code(t, err, model.ErrInvalidResource)
	}
	link := model.ResourceInput{Kind: "link", Name: file.Name, URI: "docs/readme"}
	_, _, err = e.AttachResource(ctx, task.ID, link, nil, &rev)
	clean(t, err)
	if len(m.blobs) != 0 {
		t.Fatal(m.blobs)
	}
	_, reader, err := e.ReadResource(ctx, "task-001", file.Name)
	clean(t, err)
	data, err := io.ReadAll(reader)
	clean(t, err)
	clean(t, reader.Close())
	if string(data) != link.URI {
		t.Fatal(string(data))
	}
	_, _, err = e.AttachResource(ctx, task.ID, file, strings.NewReader("old"), nil)
	clean(t, err)
	snap, err := e.Export(ctx)
	clean(t, err)
	if string(snap.Blobs[task.ID+"/"+file.Name]) != "old" {
		t.Fatal(snap)
	}
	m.failCommit = true
	_, _, err = e.AttachResource(ctx, task.ID, file, strings.NewReader("new"), nil)
	if err == nil {
		t.Fatal("expected failed commit")
	}
	m.failCommit = false
	if string(m.blobs[task.ID+"/"+file.Name]) != "old" {
		t.Fatal(m.blobs)
	}
	_, err = e.RemoveResource(ctx, "task-001", file.Name, nil)
	clean(t, err)
	if len(m.blobs) != 0 {
		t.Fatal(m.blobs)
	}
	_, err = e.Import(ctx, snap, &rev)
	code(t, err, model.ErrRevisionConflict)
	if len(m.blobs) != 0 {
		t.Fatal("stale import wrote blobs")
	}
	snap.Counters = nil
	snap.Revision = 700
	current := m.state.Revision
	newRev, err := e.Import(ctx, snap, &current)
	clean(t, err)
	if newRev != current+1 {
		t.Fatal(newRev)
	}
	copy, err := e.Export(ctx)
	clean(t, err)
	if !reflect.DeepEqual(copy.Blobs, snap.Blobs) || !reflect.DeepEqual(copy.Elements, snap.Elements) || copy.Counters["task"] != 1 {
		t.Fatal(copy)
	}
	rs, _, err := e.ListResources(ctx, "task-001")
	clean(t, err)
	if len(rs) != 1 {
		t.Fatal(rs)
	}
	_, err = e.Delete(ctx, task.ID, nil)
	clean(t, err)
	if len(m.blobs) != 0 {
		t.Fatal(m.blobs)
	}
}

func TestInvalidSnapshotsAreAtomic(t *testing.T) {
	e, _ := fixture()
	ctx := t.Context()
	create(t, e, "epic", "")
	create(t, e, "task", "")
	base, err := e.Export(ctx)
	clean(t, err)
	for _, edit := range []func(*model.Snapshot){
		func(s *model.Snapshot) { s.Project = "../bad" }, func(s *model.Snapshot) { s.SchemaVersion = 0 },
		func(s *model.Snapshot) { s.Elements[1].ID = s.Elements[0].ID }, func(s *model.Snapshot) { s.Elements[0].ParentID = s.Elements[1].ID },
		func(s *model.Snapshot) { s.Elements[1].BlockedBy = []string{s.Elements[1].ID} }, func(s *model.Snapshot) { s.Elements[1].BlockedBy = []string{"task-404"} },
		func(s *model.Snapshot) { s.Elements[1].Resources = []model.Resource{{Name: "../bad", Kind: "file"}} }, func(s *model.Snapshot) { s.Blobs = map[string][]byte{"extra": {1}} },
		func(s *model.Snapshot) { s.Elements[1].Resources = []model.Resource{{Name: "file", Kind: "file"}} },
		func(s *model.Snapshot) {
			s.Elements[1].Resources = []model.Resource{{Name: "file", Kind: "file", Size: 1, SHA256: "wrong"}}
			s.Blobs = map[string][]byte{"TASK-001/file": {1}}
		},
	} {
		s, err := e.Export(ctx)
		clean(t, err)
		edit(&s)
		_, err = e.Import(ctx, s, nil)
		if err == nil {
			t.Fatal("accepted invalid snapshot")
		}
		got, err := e.Export(ctx)
		clean(t, err)
		if !reflect.DeepEqual(base, got) {
			t.Fatal(got)
		}
	}
}
