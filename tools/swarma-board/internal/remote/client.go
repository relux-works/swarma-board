package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/relux-works/swarma-board/internal/model"
)

type ClientOptions struct {
	Endpoint, Project, Token string
	HTTPClient               *http.Client
}

type Client struct {
	base, endpoint, project, token string
	http                           *http.Client
	owned                          *http.Transport
}

var _ model.DataProvider = (*Client)(nil)

func NewClient(opts ClientOptions) (*Client, error) {
	if opts.Project != "" {
		if err := checkProject(opts.Project); err != nil {
			return nil, err
		}
	}
	u, err := url.Parse(opts.Endpoint)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, invalid("invalid endpoint")
	}
	c := &Client{endpoint: strings.TrimRight(opts.Endpoint, "/"), project: opts.Project, token: opts.Token, http: opts.HTTPClient}
	if c.http == nil {
		c.http = &http.Client{}
	}
	switch u.Scheme {
	case "http", "https":
		if u.Hostname() == "" {
			return nil, invalid("endpoint requires a host")
		}
		c.base = strings.TrimRight(u.String(), "/")
	case "unix":
		if u.Host != "" || !filepath.IsAbs(u.Path) {
			return nil, invalid("unix endpoint requires an absolute socket path")
		}
		socket := u.Path
		dialer := &net.Dialer{}
		c.owned = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		}}
		copyClient := *c.http
		copyClient.Transport = c.owned
		c.http = &copyClient
		c.base = "http://unix"
	default:
		return nil, invalid("unsupported endpoint scheme")
	}
	return c, nil
}

func (c *Client) Close() error {
	if c.owned != nil {
		c.owned.CloseIdleConnections()
	}
	return nil
}

// Absolute routes address the server. Relative routes address the selected project.
func (c *Client) send(ctx context.Context, method, route string, body io.Reader, headers http.Header, expected *model.Revision) (*http.Response, error) {
	if !strings.HasPrefix(route, "/") {
		if c.project == "" {
			return nil, invalid("a project is required")
		}
		route = projectsPath + "/" + c.project + "/" + route
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+route, body)
	if err != nil {
		return nil, invalid(err.Error())
	}
	if headers != nil {
		req.Header = headers
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if expected != nil {
		req.Header.Set("If-Match", revisionTag(*expected))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, model.NewError(model.ErrTransportError, err.Error())
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return resp, nil
	}
	defer resp.Body.Close()
	var envelope errorMessage
	decoder := json.NewDecoder(resp.Body)
	decoder.UseNumber() // Details may contain revisions larger than a float64 can represent.
	if decoder.Decode(&envelope) == nil && envelope.Error != nil {
		return nil, envelope.Error
	}
	return nil, model.NewError(model.ErrTransportError, "unexpected HTTP response: "+resp.Status)
}

func readJSON(resp *http.Response, out any) error {
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return model.NewError(model.ErrTransportError, err.Error())
	}
	return nil
}

func (c *Client) json(ctx context.Context, method, route string, input any, rev *model.Revision, out any) error {
	var body io.Reader
	var h http.Header
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return invalid(err.Error())
		}
		body = bytes.NewReader(data)
		h = http.Header{"Content-Type": {"application/json"}}
	}
	resp, err := c.send(ctx, method, route, body, h, rev)
	if err != nil {
		return err
	}
	return readJSON(resp, out)
}

func (c *Client) ServerVersion(ctx context.Context) (model.ServerVersion, error) {
	var out model.ServerVersion
	err := c.json(ctx, "GET", "/v1/version", nil, nil, &out)
	return out, err
}

func (c *Client) ListProjects(ctx context.Context) ([]string, error) {
	var out projectsMessage
	err := c.json(ctx, "GET", projectsPath, nil, nil, &out)
	return out.Projects, err
}

func (c *Client) CreateProject(ctx context.Context, project string) error {
	if err := checkProject(project); err != nil {
		return err
	}
	var out projectMessage
	return c.json(ctx, "POST", projectsPath, projectMessage{project}, nil, &out)
}

func (c *Client) Info(ctx context.Context) (model.BoardInfo, error) {
	var out model.BoardInfo
	err := c.json(ctx, "GET", "info", nil, nil, &out)
	if err == nil {
		out.Mode = "remote"
		out.Target = c.endpoint
	}
	return out, err
}

func (c *Client) List(ctx context.Context, f model.ListFilter) ([]model.Element, model.Revision, error) {
	params := url.Values{}
	for k, v := range map[string]string{"type": f.Type, "status": f.Status, "parent": f.ParentID, "repo": f.Repo, "assignee": f.Assignee, "label": f.Label, "search": f.Search} {
		if v != "" {
			params.Set(k, v)
		}
	}
	if f.Blocked != nil {
		params.Set("blocked", strconv.FormatBool(*f.Blocked))
	}
	var out elementsMessage
	err := c.json(ctx, "GET", "elements?"+params.Encode(), nil, nil, &out)
	return out.Elements, out.Revision, err
}

func elementPath(id string) string { return "elements/" + url.PathEscape(id) }

func (c *Client) element(ctx context.Context, method, path string, in any, expected *model.Revision) (model.Element, model.Revision, error) {
	var out elementMessage
	err := c.json(ctx, method, path, in, expected, &out)
	return out.Element, out.Revision, err
}

func (c *Client) revision(ctx context.Context, method, path string, in any, expected *model.Revision) (model.Revision, error) {
	var out revisionMessage
	err := c.json(ctx, method, path, in, expected, &out)
	return out.Revision, err
}

func (c *Client) Get(ctx context.Context, id string) (model.Element, model.Revision, error) {
	return c.element(ctx, "GET", elementPath(id), nil, nil)
}

func (c *Client) Create(ctx context.Context, in model.CreateInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "POST", "elements", in, expected)
}

func (c *Client) Update(ctx context.Context, id string, in model.UpdatePatch, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "PATCH", elementPath(id), in, expected)
}

func (c *Client) Delete(ctx context.Context, id string, expected *model.Revision) (model.Revision, error) {
	return c.revision(ctx, "DELETE", elementPath(id), nil, expected)
}

func (c *Client) Link(ctx context.Context, id, blocker string, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "POST", elementPath(id)+"/links", blockerInput{blocker}, expected)
}

func (c *Client) Unlink(ctx context.Context, id, blocker string, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "DELETE", elementPath(id)+"/links/"+url.PathEscape(blocker), nil, expected)
}

func (c *Client) Claim(ctx context.Context, id string, in model.ClaimInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "POST", elementPath(id)+"/claim", in, expected)
}

func (c *Client) Release(ctx context.Context, id string, in model.ReleaseInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "POST", elementPath(id)+"/release", in, expected)
}

func (c *Client) AddNote(ctx context.Context, id, author, text string, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "POST", elementPath(id)+"/notes", noteInput{author, text}, expected)
}

func (c *Client) ChecklistOp(ctx context.Context, id string, in model.ChecklistAction, expected *model.Revision) (model.Element, model.Revision, error) {
	return c.element(ctx, "POST", elementPath(id)+"/checklist", in, expected)
}

func resourcePath(id, name string) (string, error) {
	if err := model.ValidateResourceName(name); err != nil {
		return "", err
	}
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return elementPath(id) + "/resources/" + strings.Join(parts, "/"), nil
}

func (c *Client) AttachResource(ctx context.Context, id string, in model.ResourceInput, content io.Reader, expected *model.Revision) (model.Resource, model.Revision, error) {
	var out resourceMessage
	if c.project == "" {
		return out.Resource, 0, invalid("a project is required")
	}
	path, err := resourcePath(id, in.Name)
	if err != nil {
		return out.Resource, 0, err
	}
	switch in.Kind {
	case model.ResourceKindLink:
		err = c.json(ctx, "PUT", path, in, expected, &out)
	case model.ResourceKindFile:
		h := make(http.Header)
		h.Set("Content-Type", "application/octet-stream")
		h.Set(resourceKind, in.Kind)
		h.Set(resourceDescription, url.PathEscape(in.Description))
		resp, sendErr := c.send(ctx, "PUT", path, content, h, expected)
		if sendErr != nil {
			return out.Resource, 0, sendErr
		}
		err = readJSON(resp, &out)
	default:
		err = invalid("expected a file or link resource")
	}
	return out.Resource, out.Revision, err
}

func (c *Client) ListResources(ctx context.Context, id string) ([]model.Resource, model.Revision, error) {
	var out resourcesMessage
	err := c.json(ctx, "GET", elementPath(id)+"/resources", nil, nil, &out)
	return out.Resources, out.Revision, err
}

func (c *Client) ReadResource(ctx context.Context, id, name string) (model.Resource, io.ReadCloser, error) {
	if c.project == "" {
		return model.Resource{}, nil, invalid("a project is required")
	}
	path, err := resourcePath(id, name)
	if err != nil {
		return model.Resource{}, nil, err
	}
	resp, err := c.send(ctx, "GET", path, nil, nil, nil)
	if err != nil {
		return model.Resource{}, nil, err
	}
	h := resp.Header
	res := model.Resource{Name: h.Get(resourceName), Kind: h.Get(resourceKind), URI: h.Get(resourceURI), SHA256: h.Get(resourceSHA), Description: description(h)}
	if res.Kind == model.ResourceKindFile && resp.ContentLength >= 0 {
		res.Size = resp.ContentLength
	}
	res.CreatedAt, _ = time.Parse(time.RFC3339Nano, h.Get(resourceCreated))
	return res, resp.Body, nil
}

func (c *Client) RemoveResource(ctx context.Context, id, name string, expected *model.Revision) (model.Revision, error) {
	if c.project == "" {
		return 0, invalid("a project is required")
	}
	path, err := resourcePath(id, name)
	if err != nil {
		return 0, err
	}
	return c.revision(ctx, "DELETE", path, nil, expected)
}

func (c *Client) Plan(ctx context.Context, opts model.PlanOptions) (model.Plan, model.Revision, error) {
	params := url.Values{"scope": {opts.ScopeID}, "active": {strconv.FormatBool(opts.Active)}}
	var out planMessage
	err := c.json(ctx, "GET", "plan?"+params.Encode(), nil, nil, &out)
	return out.Plan, out.Revision, err
}

func (c *Client) Frontier(ctx context.Context, opts model.FrontierOptions) ([]model.FrontierItem, model.Revision, error) {
	params := url.Values{"type": {opts.Type}, "repo": {opts.Repo}, "include_assigned": {strconv.FormatBool(opts.IncludeAssigned)}}
	var out frontierMessage
	err := c.json(ctx, "GET", "frontier?"+params.Encode(), nil, nil, &out)
	return out.Items, out.Revision, err
}

func (c *Client) Diagnose(ctx context.Context) (model.DiagnoseReport, error) {
	var out model.DiagnoseReport
	err := c.json(ctx, "GET", "diagnose", nil, nil, &out)
	return out, err
}

func (c *Client) Export(ctx context.Context) (model.Snapshot, error) {
	var out model.Snapshot
	err := c.json(ctx, "GET", "export", nil, nil, &out)
	return out, err
}

func (c *Client) Import(ctx context.Context, in model.Snapshot, expected *model.Revision) (model.Revision, error) {
	return c.revision(ctx, "POST", "import", in, expected)
}
