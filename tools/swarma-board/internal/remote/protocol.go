// Package remote serves and consumes the v1 board API over HTTP.
package remote

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/relux-works/swarma-board/internal/model"
)

const (
	projectsPath        = "/v1/projects"
	resourceKind        = "X-Resource-Kind"
	resourceName        = "X-Resource-Name"
	resourceSHA         = "X-Resource-SHA256"
	resourceURI         = "X-Resource-URI"
	resourceDescription = "X-Resource-Description"
	resourceCreated     = "X-Resource-Created-At"
)

type projectMessage struct {
	Project string `json:"project"`
}

type projectsMessage struct {
	Projects []string `json:"projects"`
}

type revisionMessage struct {
	Revision model.Revision `json:"revision"`
}

type elementMessage struct {
	Element  model.Element  `json:"element"`
	Revision model.Revision `json:"revision"`
}

type elementsMessage struct {
	Elements []model.Element `json:"elements"`
	Revision model.Revision  `json:"revision"`
}

type resourceMessage struct {
	Resource model.Resource `json:"resource"`
	Revision model.Revision `json:"revision"`
}

type resourcesMessage struct {
	Resources []model.Resource `json:"resources"`
	Revision  model.Revision   `json:"revision"`
}

type planMessage struct {
	Plan     model.Plan     `json:"plan"`
	Revision model.Revision `json:"revision"`
}

type frontierMessage struct {
	Items    []model.FrontierItem `json:"items"`
	Revision model.Revision       `json:"revision"`
}

type blockerInput struct {
	BlockerID string `json:"blocker_id"`
}

type noteInput struct {
	Author string `json:"author"`
	Text   string `json:"text"`
}

type errorMessage struct {
	Error *model.Error `json:"error"`
}

func invalid(message string) error { return model.NewError(model.ErrInvalidRequest, message) }

func checkProject(project string) error {
	if !model.ValidProjectID(project) {
		return invalid("invalid project ID")
	}
	return nil
}

func revisionTag(rev model.Revision) string {
	return `"rev-` + strconv.FormatUint(uint64(rev), 10) + `"`
}

func ifMatch(h http.Header) (*model.Revision, error) {
	values := h.Values("If-Match")
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) == 1 {
		number := strings.TrimSuffix(strings.TrimPrefix(values[0], `"rev-`), `"`)
		n, err := strconv.ParseUint(number, 10, 64)
		rev := model.Revision(n)
		if err == nil && values[0] == revisionTag(rev) {
			return &rev, nil
		}
	}
	return nil, invalid("invalid If-Match revision tag")
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, err error) {
	me, ok := model.AsError(err)
	if !ok {
		me = model.NewError(model.ErrStorageError, err.Error())
	}
	writeJSON(w, model.HTTPStatus(me.Code), errorMessage{me})
}

func array[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func description(h http.Header) string {
	raw := h.Get(resourceDescription)
	if value, err := url.PathUnescape(raw); err == nil {
		return value
	}
	return raw
}
