package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/relux-works/swarma-board/internal/model"
)

// Each opened provider holds the store lock until Close, including while a
// resource is being streamed. Projects and their revisions survive reopen.
type memoryStore struct {
	mu     sync.Mutex
	boards map[string]*memoryBoard
}

type memoryBoard struct {
	store   *memoryStore
	project string
	rev     model.Revision
	element model.Element
	blobs   map[string][]byte
}

func (s *memoryStore) open(project string, create bool) (model.DataProvider, error) {
	s.mu.Lock()
	b := s.boards[project]
	if create {
		if b != nil {
			s.mu.Unlock()
			return nil, model.NewError(model.ErrAlreadyExists, "project exists")
		}
		b = &memoryBoard{store: s, project: project, blobs: make(map[string][]byte)}
		s.boards[project] = b
	}
	if b == nil {
		s.mu.Unlock()
		return nil, model.NewError(model.ErrNotFound, "missing project")
	}
	return b, nil
}

func (s *memoryStore) list() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var names []string
	for name := range s.boards {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

func (b *memoryBoard) Close() error { b.store.mu.Unlock(); return nil }
func (b *memoryBoard) Info(context.Context) (model.BoardInfo, error) {
	return model.BoardInfo{Project: b.project, Mode: "remote", Revision: b.rev}, nil
}

func (b *memoryBoard) List(_ context.Context, f model.ListFilter) ([]model.Element, model.Revision, error) {
	e := b.element
	if e.ID == "" || f.Type != "" && f.Type != e.Type || f.Status != "" && f.Status != e.Status ||
		f.ParentID != "" && f.ParentID != e.ParentID || f.Repo != "" && f.Repo != e.Repo ||
		f.Assignee != "" && f.Assignee != e.Assignee || f.Label != "" && !slices.Contains(e.Labels, f.Label) ||
		!strings.Contains(e.Title, f.Search) || f.Blocked != nil && *f.Blocked != (len(e.BlockedBy) > 0) {
		return nil, b.rev, nil
	}
	return []model.Element{e}, b.rev, nil
}

func (b *memoryBoard) Get(_ context.Context, id string) (model.Element, model.Revision, error) {
	if b.element.ID != id {
		return model.Element{}, 0, model.NewError(model.ErrNotFound, "missing element")
	}
	return b.element, b.rev, nil
}

func (b *memoryBoard) advance(expected *model.Revision) error {
	if expected != nil && *expected != b.rev {
		return model.ErrorWithDetails(model.ErrRevisionConflict, "stale revision", map[string]any{"field": "revision"})
	}
	b.rev++
	return nil
}

func (b *memoryBoard) change(id string, expected *model.Revision, apply func(*model.Element)) (model.Element, model.Revision, error) {
	if b.element.ID != id {
		return model.Element{}, 0, model.NewError(model.ErrNotFound, "missing element")
	}
	if err := b.advance(expected); err != nil {
		return model.Element{}, 0, err
	}
	apply(&b.element)
	return b.element, b.rev, nil
}

func (b *memoryBoard) Create(_ context.Context, in model.CreateInput, expected *model.Revision) (model.Element, model.Revision, error) {
	if err := b.advance(expected); err != nil {
		return model.Element{}, 0, err
	}
	b.element = model.Element{ID: "TASK-1", Type: in.Type, Title: in.Title, Repo: in.Repo, ParentID: in.ParentID, Labels: in.Labels, Status: model.StatusOpen}
	return b.element, b.rev, nil
}

func (b *memoryBoard) Update(_ context.Context, id string, in model.UpdatePatch, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) {
		if in.Title != nil {
			e.Title = *in.Title
		}
	})
}

func (b *memoryBoard) Delete(_ context.Context, id string, expected *model.Revision) (model.Revision, error) {
	_, rev, err := b.change(id, expected, func(e *model.Element) { *e = model.Element{} })
	return rev, err
}

func (b *memoryBoard) Link(_ context.Context, id, blocker string, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) { e.BlockedBy = append(e.BlockedBy, blocker) })
}

func (b *memoryBoard) Unlink(_ context.Context, id, blocker string, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) {
		e.BlockedBy = slices.DeleteFunc(e.BlockedBy, func(s string) bool { return s == blocker })
	})
}

func (b *memoryBoard) Claim(_ context.Context, id string, in model.ClaimInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) { e.Assignee, e.Branch = in.Assignee, in.Branch })
}

func (b *memoryBoard) Release(_ context.Context, id string, in model.ReleaseInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) { e.Assignee, e.Status = "", in.Status })
}

func (b *memoryBoard) AddNote(_ context.Context, id, author, text string, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) { e.Notes = append(e.Notes, model.Note{Author: author, Text: text}) })
}

func (b *memoryBoard) ChecklistOp(_ context.Context, id string, in model.ChecklistAction, expected *model.Revision) (model.Element, model.Revision, error) {
	return b.change(id, expected, func(e *model.Element) {
		if in.Op == "add" {
			e.Checklist = append(e.Checklist, model.ChecklistItem{Text: in.Text})
		}
	})
}

func (b *memoryBoard) AttachResource(_ context.Context, id string, in model.ResourceInput, r io.Reader, expected *model.Revision) (model.Resource, model.Revision, error) {
	res := model.Resource{Name: in.Name, Kind: in.Kind, URI: in.URI, Description: in.Description, CreatedAt: time.Unix(1, 123).UTC()}
	var data []byte
	if in.Kind == model.ResourceKindFile {
		var err error
		data, err = io.ReadAll(r)
		if err != nil {
			return model.Resource{}, 0, err
		}
		res.SHA256, res.Size = fmt.Sprintf("%x", sha256.Sum256(data)), int64(len(data))
	}
	_, rev, err := b.change(id, expected, func(e *model.Element) {
		e.Resources = append(e.Resources, res)
		if in.Kind == model.ResourceKindFile {
			b.blobs[id+"/"+in.Name] = data
		}
	})
	return res, rev, err
}

func (b *memoryBoard) ListResources(ctx context.Context, id string) ([]model.Resource, model.Revision, error) {
	e, rev, err := b.Get(ctx, id)
	return e.Resources, rev, err
}

func (b *memoryBoard) ReadResource(ctx context.Context, id, name string) (model.Resource, io.ReadCloser, error) {
	items, _, err := b.ListResources(ctx, id)
	if err != nil {
		return model.Resource{}, nil, err
	}
	for _, res := range items {
		if res.Name == name {
			if res.Kind == model.ResourceKindLink {
				return res, nil, nil
			}
			return res, io.NopCloser(bytes.NewReader(b.blobs[id+"/"+name])), nil
		}
	}
	return model.Resource{}, nil, model.NewError(model.ErrNotFound, "missing resource")
}

func (b *memoryBoard) RemoveResource(_ context.Context, id, name string, expected *model.Revision) (model.Revision, error) {
	_, rev, err := b.change(id, expected, func(e *model.Element) {
		e.Resources = slices.DeleteFunc(e.Resources, func(r model.Resource) bool { return r.Name == name })
		delete(b.blobs, id+"/"+name)
	})
	return rev, err
}

func (b *memoryBoard) Plan(_ context.Context, in model.PlanOptions) (model.Plan, model.Revision, error) {
	return model.Plan{ScopeID: in.ScopeID, Active: in.Active, CriticalPath: []string{b.element.ID}}, b.rev, nil
}

func (b *memoryBoard) Frontier(_ context.Context, in model.FrontierOptions) ([]model.FrontierItem, model.Revision, error) {
	if in.Type == b.element.Type && in.Repo == b.element.Repo && (b.element.Assignee == "" || in.IncludeAssigned) {
		return []model.FrontierItem{{Element: b.element}}, b.rev, nil
	}
	return nil, b.rev, nil
}

func (b *memoryBoard) Diagnose(context.Context) (model.DiagnoseReport, error) {
	return model.DiagnoseReport{Healthy: true, Revision: b.rev}, nil
}

func (b *memoryBoard) Export(context.Context) (model.Snapshot, error) {
	return model.Snapshot{Project: b.project, Revision: b.rev, SchemaVersion: model.SchemaVersion, Elements: []model.Element{b.element}, Blobs: b.blobs}, nil
}

func (b *memoryBoard) Import(_ context.Context, s model.Snapshot, expected *model.Revision) (model.Revision, error) {
	if len(s.Elements) != 1 {
		return 0, invalid("expected one test element")
	}
	if err := b.advance(expected); err != nil {
		return 0, err
	}
	b.element, b.blobs = s.Elements[0], s.Blobs
	return b.rev, nil
}

func options() ServerOptions {
	s := &memoryStore{boards: make(map[string]*memoryBoard)}
	return ServerOptions{OpenProject: s.open, ListProjects: s.list, Token: "test-token", Commit: "abc123"}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func equal(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %#v, want %#v", got, want)
	}
}

func errorCode(t *testing.T, err error, want string) *model.Error {
	t.Helper()
	me, ok := model.AsError(err)
	if !ok || me.Code != want {
		t.Fatalf("got %v, want %s", err, want)
	}
	return me
}

type trace struct {
	base             http.RoundTripper
	tag, match, path string
	status           int
}

func (tr *trace) RoundTrip(r *http.Request) (*http.Response, error) {
	tr.match, tr.path = r.Header.Get("If-Match"), r.URL.RequestURI()
	resp, err := tr.base.RoundTrip(r)
	if err == nil {
		tr.tag, tr.status = resp.Header.Get("ETag"), resp.StatusCode
	}
	return resp, err
}

func socketPath(t *testing.T) string {
	t.Helper()
	// Keep within the Unix socket address limit even with long test names.
	dir, err := os.MkdirTemp("/tmp", "sb-socket-")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "api.sock")
}

func start(t *testing.T, transport string) (string, *http.Client) {
	t.Helper()
	opts := options()
	if transport == "unix" {
		opts.UnixSocket = socketPath(t)
		stale, err := net.ListenUnix("unix", &net.UnixAddr{Name: opts.UnixSocket, Net: "unix"})
		must(t, err)
		stale.SetUnlinkOnClose(false)
		must(t, stale.Close())
	}
	s, err := NewServer(opts)
	must(t, err)
	if transport == "http" {
		ts := httptest.NewServer(s)
		t.Cleanup(ts.Close)
		return ts.URL, ts.Client()
	}
	startUnix(t, s)
	return "unix://" + opts.UnixSocket, &http.Client{}
}

func startUnix(t *testing.T, s *Server) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.ListenAndServe(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			must(t, err)
		case <-time.After(5 * time.Second):
			t.Fatal("server shutdown timed out")
		}
		if _, err := os.Lstat(s.opts.UnixSocket); !os.IsNotExist(err) {
			t.Fatalf("socket cleanup: %v", err)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", s.opts.UnixSocket, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	info, err := os.Stat(s.opts.UnixSocket)
	must(t, err)
	equal(t, info.Mode().Perm(), os.FileMode(0600))
	return cancel
}

func TestRoundTrip(t *testing.T) {
	for _, transport := range []string{"http", "unix"} {
		t.Run(transport, func(t *testing.T) { roundTrip(t, transport) })
	}
}

func roundTrip(t *testing.T, transport string) {
	endpoint, hc := start(t, transport)
	ctx := context.Background()
	opts := ClientOptions{Endpoint: endpoint, HTTPClient: hc}
	admin, err := NewClient(opts)
	must(t, err)
	defer admin.Close()
	version, err := admin.ServerVersion(ctx)
	must(t, err)
	equal(t, version, model.ServerVersion{Product: "swarma-board", Commit: "abc123", APIVersion: "v1"})
	_, err = admin.ListProjects(ctx)
	errorCode(t, err, model.ErrUnauthorized)
	_, err = admin.Info(ctx)
	errorCode(t, err, model.ErrInvalidRequest)
	opts.Token = "test-token"
	admin, err = NewClient(opts)
	must(t, err)
	defer admin.Close()
	names, err := admin.ListProjects(ctx)
	must(t, err)
	equal(t, names, []string{})
	must(t, admin.CreateProject(ctx, "board"))
	names, err = admin.ListProjects(ctx)
	must(t, err)
	equal(t, names, []string{"board"})
	opts.Project = "board"
	c, err := NewClient(opts)
	must(t, err)
	defer c.Close()
	wire := &trace{base: c.http.Transport}
	if wire.base == nil {
		wire.base = http.DefaultTransport
	}
	h := *c.http
	h.Transport = wire
	c.http = &h

	info, err := c.Info(ctx)
	must(t, err)
	equal(t, info.Project, "board")
	var rev model.Revision
	check := func(got model.Revision, err error, write bool) {
		t.Helper()
		must(t, err)
		if write {
			equal(t, wire.match, fmt.Sprintf(`"rev-%d"`, rev))
			rev++
		}
		equal(t, got, rev)
		equal(t, wire.tag, fmt.Sprintf(`"rev-%d"`, rev))
	}
	created, n, err := c.Create(ctx, model.CreateInput{Type: "task", Title: "task A&B", Repo: "pkg/core", ParentID: "EPIC-1", Labels: []string{"label"}}, &rev)
	check(n, err, true)
	equal(t, wire.status, 201)
	id := created.ID
	got, n, err := c.Get(ctx, id)
	check(n, err, false)
	equal(t, got, created)
	title := "task A+B"
	got, n, err = c.Update(ctx, id, model.UpdatePatch{Title: &title}, &rev)
	check(n, err, true)
	equal(t, got.Title, title)
	stale := rev - 1
	_, _, err = c.Update(ctx, id, model.UpdatePatch{}, &stale)
	me := errorCode(t, err, model.ErrRevisionConflict)
	equal(t, wire.status, 412)
	equal(t, me.Message, "stale revision")
	equal(t, me.Details, map[string]any{"field": "revision"})
	got, n, err = c.Link(ctx, id, "BUG-2", &rev)
	check(n, err, true)
	equal(t, got.BlockedBy, []string{"BUG-2"})
	got, n, err = c.Claim(ctx, id, model.ClaimInput{Assignee: "worker", Branch: "topic"}, &rev)
	check(n, err, true)
	equal(t, got.Branch, "topic")
	blocked := true
	filter := model.ListFilter{Type: "task", Status: "open", ParentID: "EPIC-1", Repo: "pkg/core", Assignee: "worker", Label: "label", Search: "A+B", Blocked: &blocked}
	items, n, err := c.List(ctx, filter)
	check(n, err, false)
	equal(t, items, []model.Element{got})
	query, err := url.ParseRequestURI(wire.path)
	must(t, err)
	equal(t, query.Query(), url.Values{"type": {"task"}, "status": {"open"}, "parent": {"EPIC-1"}, "repo": {"pkg/core"}, "assignee": {"worker"}, "label": {"label"}, "search": {"A+B"}, "blocked": {"true"}})
	blocked = false
	items, n, err = c.List(ctx, filter)
	check(n, err, false)
	equal(t, items, []model.Element{})
	plan, n, err := c.Plan(ctx, model.PlanOptions{ScopeID: id, Active: true})
	check(n, err, false)
	equal(t, plan, model.Plan{ScopeID: id, Active: true, CriticalPath: []string{id}})
	front, n, err := c.Frontier(ctx, model.FrontierOptions{Type: "task", Repo: "pkg/core", IncludeAssigned: true})
	check(n, err, false)
	equal(t, front, []model.FrontierItem{{Element: got}})
	got, n, err = c.Unlink(ctx, id, "BUG-2", &rev)
	check(n, err, true)
	equal(t, len(got.BlockedBy), 0)
	got, n, err = c.Release(ctx, id, model.ReleaseInput{Status: "blocked"}, &rev)
	check(n, err, true)
	equal(t, got.Assignee, "")
	equal(t, got.Status, "blocked")
	got, n, err = c.AddNote(ctx, id, "worker", "note", &rev)
	check(n, err, true)
	equal(t, got.Notes, []model.Note{{Author: "worker", Text: "note"}})
	got, n, err = c.ChecklistOp(ctx, id, model.ChecklistAction{Op: "add", Text: "review"}, &rev)
	check(n, err, true)
	equal(t, got.Checklist, []model.ChecklistItem{{Text: "review"}})

	data := []byte{0, 1, 255, 128, 10}
	file, n, err := c.AttachResource(ctx, id, model.ResourceInput{Kind: "file", Name: "contracts/api.json", Description: "schema + % Δ"}, bytes.NewReader(data), &rev)
	check(n, err, true)
	equal(t, file.Description, "schema + % Δ")
	equal(t, file.SHA256, fmt.Sprintf("%x", sha256.Sum256(data)))
	link, n, err := c.AttachResource(ctx, id, model.ResourceInput{Kind: "link", Name: "refs/a #?%2F.txt", URI: "docs/spec.md", Description: "spec"}, nil, &rev)
	check(n, err, true)
	equal(t, wire.path, "/v1/projects/board/elements/TASK-1/resources/refs/a%20%23%3F%252F.txt")
	resources, n, err := c.ListResources(ctx, id)
	check(n, err, false)
	equal(t, resources, []model.Resource{file, link})
	for _, want := range resources {
		res, body, err := c.ReadResource(ctx, id, want.Name)
		must(t, err)
		content, err := io.ReadAll(body)
		must(t, body.Close())
		must(t, err)
		equal(t, res, want)
		if want.Kind == "link" {
			equal(t, string(content), link.URI)
		} else {
			equal(t, content, data)
		}
	}
	report, err := c.Diagnose(ctx)
	must(t, err)
	equal(t, report, model.DiagnoseReport{Healthy: true, Revision: rev})
	snap, err := c.Export(ctx)
	must(t, err)
	equal(t, snap.Blobs[id+"/"+file.Name], data)
	for _, res := range resources {
		n, err = c.RemoveResource(ctx, id, res.Name, &rev)
		check(n, err, true)
	}
	n, err = c.Delete(ctx, id, &rev)
	check(n, err, true)
	_, _, err = c.Get(ctx, id)
	errorCode(t, err, model.ErrNotFound)
	n, err = c.Import(ctx, snap, &rev)
	check(n, err, true)
	restored, err := c.Export(ctx)
	must(t, err)
	snap.Revision = rev
	equal(t, restored, snap)
}

func TestListenPolicy(t *testing.T) {
	_, err := NewServer(ServerOptions{})
	errorCode(t, err, model.ErrInvalidRequest)
	for _, addr := range []string{":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0"} {
		opts := options()
		opts.Token, opts.ListenAddr = "", addr
		_, err := NewServer(opts)
		equal(t, errorCode(t, err, model.ErrInvalidRequest).Message, "non-loopback listen address requires --token")
		opts.Token = "token"
		_, err = NewServer(opts)
		must(t, err)
	}
	for _, addr := range []string{"127.0.0.1:0", "[::1]:0", "localhost:0"} {
		opts := options()
		opts.Token, opts.ListenAddr = "", addr
		_, err := NewServer(opts)
		must(t, err)
	}
}

func TestClientOptions(t *testing.T) {
	for _, endpoint := range []string{"", "ftp://127.0.0.1", "http:///missing", "unix:relative", "unix://remote/path"} {
		_, err := NewClient(ClientOptions{Endpoint: endpoint, Project: "board"})
		errorCode(t, err, model.ErrInvalidRequest)
	}
	_, err := NewClient(ClientOptions{Endpoint: "http://127.0.0.1", Project: "../bad"})
	errorCode(t, err, model.ErrInvalidRequest)
	opts := options()
	s, err := NewServer(opts)
	must(t, err)
	ts := httptest.NewTLSServer(s)
	defer ts.Close()
	c, err := NewClient(ClientOptions{Endpoint: ts.URL, HTTPClient: ts.Client()})
	must(t, err)
	v, err := c.ServerVersion(context.Background())
	must(t, err)
	equal(t, v.APIVersion, "v1")
	errorCode(t, c.CreateProject(context.Background(), "BAD"), model.ErrInvalidRequest)
}

func TestWire(t *testing.T) {
	opts := options()
	s, err := NewServer(opts)
	must(t, err)
	call := func(method, path string, h http.Header, body io.Reader) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, body)
		req.Header = h.Clone()
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		return w
	}
	fail := func(w *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		equal(t, w.Code, status)
		var envelope errorMessage
		must(t, json.Unmarshal(w.Body.Bytes(), &envelope))
		if envelope.Error == nil {
			t.Fatal("missing error")
		}
		equal(t, envelope.Error.Code, code)
	}
	health := call("GET", "/v1/health", nil, nil)
	equal(t, health.Code, 200)
	equal(t, strings.TrimSpace(health.Body.String()), `{"status":"ok"}`)
	for _, auth := range []string{"", "test-token", "Bearer wrong"} {
		fail(call("GET", "/v1/projects", http.Header{"Authorization": {auth}}, nil), 401, model.ErrUnauthorized)
	}
	h := http.Header{"Authorization": {"Bearer test-token"}}
	for _, name := range []string{"BAD", "a%2Fb", ".", "..", ""} {
		fail(call("GET", "/v1/projects/"+name+"/info", h, nil), 400, model.ErrInvalidRequest)
	}
	fail(call("POST", "/v1/projects", h, strings.NewReader(`{"project":"BAD"}`)), 400, model.ErrInvalidRequest)
	const project = "/v1/projects/board"
	const el = project + "/elements/TASK-1"
	for _, route := range []struct{ method, path string }{
		{"POST", "/v1/projects"}, {"POST", project + "/elements"}, {"PATCH", el}, {"DELETE", el},
		{"POST", el + "/links"}, {"DELETE", el + "/links/TASK-2"}, {"POST", el + "/claim"}, {"POST", el + "/release"},
		{"POST", el + "/notes"}, {"POST", el + "/checklist"}, {"PUT", el + "/resources/file"}, {"DELETE", el + "/resources/file"}, {"POST", project + "/import"},
	} {
		headers := h.Clone()
		headers.Set("If-Match", "rev-1")
		fail(call(route.method, route.path, headers, nil), 400, model.ErrInvalidRequest)
	}
	for _, tags := range [][]string{{""}, {"*"}, {`W/"rev-1"`}, {`"rev-18446744073709551616"`}, {`"rev-1"`, `"rev-2"`}} {
		headers := h.Clone()
		headers["If-Match"] = tags
		fail(call("POST", "/v1/projects", headers, nil), 400, model.ErrInvalidRequest)
	}
	equal(t, call("POST", "/v1/projects", h, strings.NewReader(`{"project":"board"}`)).Code, 201)
	for _, bad := range []string{"", "null", "{} {}", `{"type":1}`} {
		fail(call("POST", project+"/elements", h, strings.NewReader(bad)), 400, model.ErrInvalidRequest)
	}
	for _, path := range []string{"/elements?blocked=", "/plan?active=bad", "/frontier?include_assigned=bad"} {
		fail(call("GET", project+path, h, nil), 400, model.ErrInvalidRequest)
	}
	overJSON := io.MultiReader(strings.NewReader("{}"), io.LimitReader(zeroReader{}, model.MaxJSONBytes-1))
	fail(call("POST", project+"/elements", h, overJSON), 413, model.ErrPayloadTooLarge)
	equal(t, call("POST", project+"/elements", h, strings.NewReader(`{"type":"task","title":"t"}`)).Code, 201)
	headers := h.Clone()
	headers.Set(resourceKind, "file")
	fail(call("PUT", el+"/resources/file", headers, io.LimitReader(zeroReader{}, model.MaxResourceBytes+1)), 413, model.ErrPayloadTooLarge)
	equal(t, call("GET", el+"/resources", h, nil).Header().Get("ETag"), `"rev-1"`)
	headers.Set(resourceDescription, "raw Δ")
	equal(t, call("PUT", el+"/resources/file", headers, strings.NewReader("data")).Code, 200)
	res := call("GET", el+"/resources/file", h, nil)
	for _, key := range []string{resourceKind, resourceName, resourceSHA, resourceURI, resourceDescription} {
		if _, ok := res.Header()[http.CanonicalHeaderKey(key)]; !ok {
			t.Errorf("missing %s", key)
		}
	}
	equal(t, description(res.Header()), "raw Δ")
	headers.Set(resourceKind, "link")
	headers.Set(resourceURI, "docs/ref")
	equal(t, call("PUT", el+"/resources/link", headers, nil).Code, 200)
	res = call("GET", el+"/resources/link", h, nil)
	equal(t, res.Header().Get(resourceURI), "docs/ref")
	equal(t, res.Body.String(), "docs/ref")
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestSocketPathProtection(t *testing.T) {
	path := socketPath(t)
	opts := options()
	opts.UnixSocket = path
	s, err := NewServer(opts)
	must(t, err)
	must(t, os.WriteFile(path, []byte("keep"), 0600))
	errorCode(t, s.ListenAndServe(context.Background()), model.ErrInvalidRequest)
	content, err := os.ReadFile(path)
	must(t, err)
	equal(t, string(content), "keep")
	must(t, os.Remove(path))
	live, err := net.Listen("unix", path)
	must(t, err)
	defer live.Close()
	errorCode(t, s.ListenAndServe(context.Background()), model.ErrInvalidRequest)
	c, err := net.Dial("unix", path)
	must(t, err)
	c.Close()
}

func TestUnixShutdownDrainsRequest(t *testing.T) {
	opts := options()
	opts.UnixSocket = socketPath(t)
	opts.ListenAddr = "127.0.0.1:0"
	entered, finish := make(chan struct{}), make(chan struct{})
	opts.ListProjects = func() ([]string, error) {
		close(entered)
		<-finish
		return []string{"board"}, nil
	}
	s, err := NewServer(opts)
	must(t, err)
	cancel := startUnix(t, s)
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	c, err := NewClient(ClientOptions{Endpoint: "unix://" + opts.UnixSocket, Token: opts.Token})
	must(t, err)
	defer c.Close()
	ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
	defer stop()
	done := make(chan error, 1)
	go func() {
		names, err := c.ListProjects(ctx)
		if err == nil && !slices.Equal(names, []string{"board"}) {
			err = fmt.Errorf("unexpected project list %v", names)
		}
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("request ended before list: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	cancel()
	for {
		if _, err := os.Lstat(opts.UnixSocket); os.IsNotExist(err) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("socket still listening after cancellation")
		case <-time.After(time.Millisecond):
		}
	}
	release()
	must(t, <-done)
}
