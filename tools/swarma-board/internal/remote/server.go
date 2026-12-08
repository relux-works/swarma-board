package remote

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/relux-works/swarma-board/internal/model"
)

type ProjectOpener func(projectID string, create bool) (model.DataProvider, error)
type ProjectLister func() ([]string, error)

type ServerOptions struct {
	OpenProject  ProjectOpener
	ListProjects ProjectLister
	Token        string
	Commit       string
	ListenAddr   string
	UnixSocket   string
}

type Server struct {
	opts ServerOptions
	mux  *http.ServeMux
}

func NewServer(opts ServerOptions) (*Server, error) {
	if opts.OpenProject == nil {
		return nil, invalid("project opener is required")
	}
	if opts.ListenAddr != "" && opts.Token == "" {
		host, _, err := net.SplitHostPort(opts.ListenAddr)
		if err != nil || !(host == "127.0.0.1" || host == "::1" || strings.EqualFold(host, "localhost")) {
			return nil, invalid("non-loopback listen address requires --token")
		}
	}
	s := &Server{opts: opts, mux: http.NewServeMux()}
	s.routes()
	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.opts.Token != "" && r.URL.Path != "/v1/health" && r.URL.Path != "/v1/version" {
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !bearer || subtle.ConstantTimeCompare([]byte(token), []byte(s.opts.Token)) != 1 {
			w.Header().Set("WWW-Authenticate", "Bearer")
			writeError(w, model.NewError(model.ErrUnauthorized, "invalid bearer token"))
			return
		}
	}
	// Check the project before ServeMux can redirect an empty or dot segment.
	if rest, ok := strings.CutPrefix(r.URL.EscapedPath(), projectsPath+"/"); ok {
		segment, _, _ := strings.Cut(rest, "/")
		project, _ := url.PathUnescape(segment)
		if err := checkProject(project); err != nil {
			writeError(w, err)
			return
		}
	}
	s.mux.ServeHTTP(w, r)
}

type request struct {
	*http.Request
	w        http.ResponseWriter
	p        model.DataProvider
	id       string
	body     []byte
	expected *model.Revision
}

type operation func(*request) error

func (s *Server) handle(pattern string, op operation) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		q := &request{Request: r, w: w, id: r.PathValue("id")}
		if err := q.prepare(); err != nil {
			writeError(w, err)
			return
		}
		if project := r.PathValue("project"); project != "" {
			if err := checkProject(project); err != nil {
				writeError(w, err)
				return
			}
			p, err := s.opts.OpenProject(project, false)
			if err != nil {
				writeError(w, err)
				return
			}
			defer p.Close()
			q.p = p
		}
		if err := op(q); err != nil {
			writeError(w, err)
		}
	})
}

func (q *request) prepare() error {
	var err error
	if q.Method != http.MethodGet && q.Method != http.MethodHead {
		q.expected, err = ifMatch(q.Header)
		if err != nil {
			return err
		}
	}
	if q.Body == nil || q.Body == http.NoBody {
		return nil
	}
	limit := int64(model.MaxJSONBytes)
	if q.Method == http.MethodPut && q.Header.Get(resourceKind) == model.ResourceKindFile {
		limit = model.MaxResourceBytes
	}
	reader := http.MaxBytesReader(q.w, q.Body, limit)
	defer reader.Close()
	q.body, err = io.ReadAll(reader)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return model.NewError(model.ErrPayloadTooLarge, "request body exceeds size limit")
	}
	if err != nil {
		return invalid("could not read request body")
	}
	return nil
}

func withInput[T any](op func(*request, T) error) operation {
	return func(q *request) error {
		var in *T
		if err := json.Unmarshal(q.body, &in); err != nil || in == nil {
			return invalid("expected a JSON object")
		}
		return op(q, *in)
	}
}

func (q *request) reply(status int, body any, rev model.Revision) error {
	q.w.Header().Set("ETag", revisionTag(rev))
	writeJSON(q.w, status, body)
	return nil
}

func (q *request) element(e model.Element, rev model.Revision, err error) error {
	if err != nil {
		return err
	}
	status := http.StatusOK
	if q.Method == http.MethodPost && q.id == "" {
		status = http.StatusCreated
	}
	return q.reply(status, elementMessage{e, rev}, rev)
}

func (q *request) revision(rev model.Revision, err error) error {
	if err != nil {
		return err
	}
	return q.reply(http.StatusOK, revisionMessage{rev}, rev)
}

func (s *Server) routes() {
	s.handle("GET /v1/health", func(q *request) error {
		writeJSON(q.w, http.StatusOK, map[string]string{"status": "ok"})
		return nil
	})
	s.handle("GET /v1/version", func(q *request) error {
		writeJSON(q.w, http.StatusOK, model.ServerVersion{Product: "swarma-board", Commit: s.opts.Commit, APIVersion: "v1"})
		return nil
	})
	s.handle("GET "+projectsPath, func(q *request) error {
		if s.opts.ListProjects == nil {
			return model.NewError(model.ErrUnavailable, "project listing is unavailable")
		}
		projects, err := s.opts.ListProjects()
		if err != nil {
			return err
		}
		writeJSON(q.w, http.StatusOK, projectsMessage{array(projects)})
		return nil
	})
	s.handle("POST "+projectsPath, withInput(func(q *request, in projectMessage) error {
		if err := checkProject(in.Project); err != nil {
			return err
		}
		p, err := s.opts.OpenProject(in.Project, true)
		if err != nil {
			return err
		}
		defer p.Close()
		writeJSON(q.w, http.StatusCreated, in)
		return nil
	}))
	const project = projectsPath + "/{project}"
	const elements = project + "/elements"
	const element = elements + "/{id}"
	const resources = element + "/resources"
	s.handle("GET "+project+"/info", func(q *request) error {
		info, err := q.p.Info(q.Context())
		if err != nil {
			return err
		}
		info.Mode = "remote"
		info.Target = ""
		writeJSON(q.w, http.StatusOK, info)
		return nil
	})
	s.handle("GET "+elements, listElements)
	s.handle("POST "+elements, withInput(func(q *request, in model.CreateInput) error {
		return q.element(q.p.Create(q.Context(), in, q.expected))
	}))
	s.handle("GET "+element, func(q *request) error {
		return q.element(q.p.Get(q.Context(), q.id))
	})
	s.handle("PATCH "+element, withInput(func(q *request, in model.UpdatePatch) error {
		return q.element(q.p.Update(q.Context(), q.id, in, q.expected))
	}))
	s.handle("DELETE "+element, func(q *request) error {
		return q.revision(q.p.Delete(q.Context(), q.id, q.expected))
	})
	s.handle("POST "+element+"/links", withInput(func(q *request, in blockerInput) error {
		return q.element(q.p.Link(q.Context(), q.id, in.BlockerID, q.expected))
	}))
	s.handle("DELETE "+element+"/links/{blocker}", func(q *request) error {
		return q.element(q.p.Unlink(q.Context(), q.id, q.PathValue("blocker"), q.expected))
	})
	s.handle("POST "+element+"/claim", withInput(func(q *request, in model.ClaimInput) error {
		return q.element(q.p.Claim(q.Context(), q.id, in, q.expected))
	}))
	s.handle("POST "+element+"/release", withInput(func(q *request, in model.ReleaseInput) error {
		return q.element(q.p.Release(q.Context(), q.id, in, q.expected))
	}))
	s.handle("POST "+element+"/notes", withInput(func(q *request, in noteInput) error {
		return q.element(q.p.AddNote(q.Context(), q.id, in.Author, in.Text, q.expected))
	}))
	s.handle("POST "+element+"/checklist", withInput(func(q *request, in model.ChecklistAction) error {
		return q.element(q.p.ChecklistOp(q.Context(), q.id, in, q.expected))
	}))
	s.handle("GET "+resources, func(q *request) error {
		items, rev, err := q.p.ListResources(q.Context(), q.id)
		if err != nil {
			return err
		}
		return q.reply(http.StatusOK, resourcesMessage{array(items), rev}, rev)
	})
	s.handle("PUT "+resources+"/{name...}", putResource)
	s.handle("GET "+resources+"/{name...}", getResource)
	s.handle("DELETE "+resources+"/{name...}", func(q *request) error {
		name := q.PathValue("name")
		if err := model.ValidateResourceName(name); err != nil {
			return err
		}
		return q.revision(q.p.RemoveResource(q.Context(), q.id, name, q.expected))
	})
	s.handle("GET "+project+"/plan", func(q *request) error {
		params := q.URL.Query()
		active, err := boolParam(params, "active")
		if err != nil {
			return err
		}
		plan, rev, err := q.p.Plan(q.Context(), model.PlanOptions{ScopeID: params.Get("scope"), Active: active != nil && *active})
		if err != nil {
			return err
		}
		return q.reply(http.StatusOK, planMessage{plan, rev}, rev)
	})
	s.handle("GET "+project+"/frontier", func(q *request) error {
		params := q.URL.Query()
		assigned, err := boolParam(params, "include_assigned")
		if err != nil {
			return err
		}
		items, rev, err := q.p.Frontier(q.Context(), model.FrontierOptions{IncludeAssigned: assigned != nil && *assigned, Type: params.Get("type"), Repo: params.Get("repo")})
		if err != nil {
			return err
		}
		return q.reply(http.StatusOK, frontierMessage{array(items), rev}, rev)
	})
	s.handle("GET "+project+"/diagnose", func(q *request) error {
		report, err := q.p.Diagnose(q.Context())
		if err != nil {
			return err
		}
		writeJSON(q.w, http.StatusOK, report)
		return nil
	})
	s.handle("GET "+project+"/export", func(q *request) error {
		snap, err := q.p.Export(q.Context())
		if err != nil {
			return err
		}
		writeJSON(q.w, http.StatusOK, snap)
		return nil
	})
	s.handle("POST "+project+"/import", withInput(func(q *request, in model.Snapshot) error {
		return q.revision(q.p.Import(q.Context(), in, q.expected))
	}))
	s.mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, model.NewError(model.ErrNotFound, "route not found"))
	})
}

func boolParam(params url.Values, key string) (*bool, error) {
	if !params.Has(key) {
		return nil, nil
	}
	value, err := strconv.ParseBool(params.Get(key))
	if err != nil {
		return nil, invalid("invalid boolean for " + key)
	}
	return &value, nil
}

func listElements(q *request) error {
	params := q.URL.Query()
	blocked, err := boolParam(params, "blocked")
	if err != nil {
		return err
	}
	items, rev, err := q.p.List(q.Context(), model.ListFilter{
		Type: params.Get("type"), Status: params.Get("status"), ParentID: params.Get("parent"),
		Repo: params.Get("repo"), Assignee: params.Get("assignee"), Label: params.Get("label"), Search: params.Get("search"), Blocked: blocked,
	})
	if err != nil {
		return err
	}
	return q.reply(http.StatusOK, elementsMessage{array(items), rev}, rev)
}

func putResource(q *request) error {
	name := q.PathValue("name")
	if err := model.ValidateResourceName(name); err != nil {
		return err
	}
	in := model.ResourceInput{Name: name, Kind: q.Header.Get(resourceKind), Description: description(q.Header)}
	media, _, _ := mime.ParseMediaType(q.Header.Get("Content-Type"))
	var content io.Reader
	switch {
	case in.Kind == model.ResourceKindFile:
		content = bytes.NewReader(q.body)
	case in.Kind == model.ResourceKindLink || in.Kind == "" && media == "application/json":
		if media == "application/json" || bytes.HasPrefix(bytes.TrimSpace(q.body), []byte("{")) {
			if err := json.Unmarshal(q.body, &in); err != nil {
				return invalid("invalid resource input")
			}
			if in.Name != name || in.Kind != "" && in.Kind != model.ResourceKindLink {
				return invalid("resource input conflicts with request")
			}
		} else {
			in.URI = q.Header.Get(resourceURI)
			if in.URI == "" {
				in.URI = string(q.body)
			}
		}
		in.Kind = model.ResourceKindLink
		if err := model.ValidateLinkURI(in.URI); err != nil {
			return err
		}
	default:
		return invalid("expected a file or link resource")
	}
	res, rev, err := q.p.AttachResource(q.Context(), q.id, in, content, q.expected)
	if err != nil {
		return err
	}
	return q.reply(http.StatusOK, resourceMessage{res, rev}, rev)
}

func getResource(q *request) error {
	name := q.PathValue("name")
	if err := model.ValidateResourceName(name); err != nil {
		return err
	}
	res, body, err := q.p.ReadResource(q.Context(), q.id, name)
	if err != nil {
		return err
	}
	if body != nil {
		defer body.Close()
	}
	h := q.w.Header()
	h.Set(resourceKind, res.Kind)
	h.Set(resourceName, res.Name)
	h.Set(resourceSHA, res.SHA256)
	h.Set(resourceURI, res.URI)
	h.Set(resourceDescription, url.PathEscape(res.Description))
	if !res.CreatedAt.IsZero() {
		h.Set(resourceCreated, res.CreatedAt.Format(time.RFC3339Nano))
	}
	if res.Kind == model.ResourceKindLink {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(q.w, res.URI)
		return nil
	}
	if body == nil {
		return model.NewError(model.ErrStorageError, "missing resource content")
	}
	h.Set("Content-Type", "application/octet-stream")
	if res.Size > 0 {
		h.Set("Content-Length", strconv.FormatInt(res.Size, 10))
	}
	q.w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(q.w, body); err != nil {
		panic(http.ErrAbortHandler)
	}
	return nil
}

func listenUnix(path string) (net.Listener, error) {
	fi, err := os.Lstat(path)
	switch {
	case err == nil:
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, invalid("socket path exists and is not a socket")
		}
		conn, err := net.DialTimeout("unix", path, time.Second)
		if err == nil {
			conn.Close()
			return nil, invalid("socket is already in use")
		}
		if !errors.Is(err, syscall.ECONNREFUSED) {
			return nil, err
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	// Go's UnixListener unlinks the bound socket on Close.
	if err := os.Chmod(path, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

func (s *Server) ListenAndServe(ctx context.Context) error {
	var listeners []net.Listener
	defer func() {
		for _, ln := range listeners {
			ln.Close()
		}
	}()
	if s.opts.ListenAddr != "" {
		ln, err := net.Listen("tcp", s.opts.ListenAddr)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
	}
	if s.opts.UnixSocket != "" {
		ln, err := listenUnix(s.opts.UnixSocket)
		if err != nil {
			return err
		}
		listeners = append(listeners, ln)
	}
	if len(listeners) == 0 {
		return invalid("a listen address or socket is required")
	}
	srv := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, len(listeners))
	for _, ln := range listeners {
		go func() { done <- srv.Serve(ln) }()
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-done:
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		srv.Close()
		return err
	}
	return serveErr
}
