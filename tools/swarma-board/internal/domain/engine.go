// Package domain implements board operations over a revisioned storage backend.
package domain

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/relux-works/swarma-board/internal/model"
)

type BlobStore interface {
	WriteBlob(ctx context.Context, elementID, name string, data []byte) error
	ReadBlob(ctx context.Context, elementID, name string) (io.ReadCloser, error)
	DeleteBlob(ctx context.Context, elementID, name string) error
	HasBlob(ctx context.Context, elementID, name string) (bool, error)
}

// Load returns an independent snapshot. Update checks expected under a write lock,
// discards edits when fn fails, and advances the revision once on commit.
type StorageBackend interface {
	BlobStore
	Mode() string
	Target() string
	Load(ctx context.Context) (model.BoardState, error)
	Update(ctx context.Context, expected *model.Revision, fn func(*model.BoardState) error) (model.Revision, error)
	Close() error
}

// Transactional backends can keep blob access under the same lock as metadata
// and stage blob writes until the revision commits.
type transactional interface {
	View(context.Context, func(*model.BoardState, BlobStore) error) error
	UpdateWithBlobs(context.Context, *model.Revision, func(*model.BoardState, BlobStore) error) (model.Revision, error)
}

type Engine struct {
	basicBlobs sync.RWMutex // Coordinates metadata and blob access on basic backends.
	backend    StorageBackend
	now        func() time.Time
}

var _ model.DataProvider = (*Engine)(nil)

func NewEngine(backend StorageBackend, now func() time.Time) *Engine {
	if now == nil {
		now = time.Now
	}
	return &Engine{backend: backend, now: now}
}

func (e *Engine) Close() error { return e.backend.Close() }

func (e *Engine) view(ctx context.Context, fn func(*model.BoardState, BlobStore) error) error {
	if b, ok := e.backend.(transactional); ok {
		return b.View(ctx, fn)
	}
	e.basicBlobs.RLock()
	defer e.basicBlobs.RUnlock()
	s, err := e.backend.Load(ctx)
	if err != nil {
		return err
	}
	return fn(&s, e.backend)
}

func (e *Engine) write(ctx context.Context, expected *model.Revision, fn func(*model.BoardState, BlobStore) error) (model.Revision, error) {
	edit := func(s *model.BoardState, b BlobStore) error {
		if err := fn(s, b); err != nil {
			return err
		}
		s.UpdatedAt = e.now().UTC()
		return nil
	}
	if b, ok := e.backend.(transactional); ok {
		return b.UpdateWithBlobs(ctx, expected, edit)
	}
	e.basicBlobs.Lock()
	defer e.basicBlobs.Unlock()
	return e.writeBasic(ctx, expected, edit)
}

func key(id string) string     { return strings.ToUpper(id) }
func invalid(msg string) error { return model.NewError(model.ErrInvalidRequest, msg) }
func missing(id string) error  { return model.NewError(model.ErrNotFound, "not found: "+id) }

func lookup(s *model.BoardState, id string) (*model.Element, error) {
	for i := range s.Elements {
		if strings.EqualFold(s.Elements[i].ID, id) {
			return &s.Elements[i], nil
		}
	}
	return nil, missing(id)
}

func (e *Engine) Info(ctx context.Context) (model.BoardInfo, error) {
	s, err := e.backend.Load(ctx)
	if err != nil {
		return model.BoardInfo{}, err
	}
	info := model.BoardInfo{
		Project: s.Project, Mode: e.backend.Mode(), Target: e.backend.Target(),
		Revision: s.Revision, TotalElements: len(s.Elements),
		ByType: map[string]int{}, ByStatus: map[string]int{},
	}
	for _, el := range s.Elements {
		info.ByType[el.Type]++
		info.ByStatus[el.Status]++
	}
	return info, nil
}

func (e *Engine) Get(ctx context.Context, id string) (model.Element, model.Revision, error) {
	s, err := e.backend.Load(ctx)
	if err != nil {
		return model.Element{}, 0, err
	}
	el, err := lookup(&s, id)
	if err != nil {
		return model.Element{}, s.Revision, err
	}
	return *el, s.Revision, nil
}

func (e *Engine) List(ctx context.Context, f model.ListFilter) ([]model.Element, model.Revision, error) {
	s, err := e.backend.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	g := newGraph(&s)
	result := []model.Element{}
	for _, id := range g.ids {
		el := g.nodes[id]
		if f.Type != "" && el.Type != f.Type || f.Status != "" && el.Status != f.Status ||
			f.ParentID != "" && !strings.EqualFold(el.ParentID, f.ParentID) || f.Repo != "" && el.Repo != f.Repo ||
			f.Assignee != "" && el.Assignee != f.Assignee {
			continue
		}
		if f.Label != "" && !slices.Contains(el.Labels, strings.ToLower(strings.TrimSpace(f.Label))) {
			continue
		}
		if f.Search != "" && !strings.Contains(strings.ToLower(strings.Join([]string{el.ID, el.Title, el.Description, el.AcceptanceCriteria}, " ")), strings.ToLower(f.Search)) {
			continue
		}
		if f.Blocked != nil && g.blocked(el) != *f.Blocked {
			continue
		}
		result = append(result, *el)
	}
	return result, s.Revision, nil
}

func (e *Engine) mutate(ctx context.Context, id string, expected *model.Revision, fn func(*model.BoardState, *model.Element) error) (model.Element, model.Revision, error) {
	var result model.Element
	rev, err := e.write(ctx, expected, func(s *model.BoardState, _ BlobStore) error {
		el, err := lookup(s, id)
		if err != nil {
			return err
		}
		if err = fn(s, el); err != nil {
			return err
		}
		el.UpdatedAt = e.now().UTC()
		result = *el
		return nil
	})
	if err != nil {
		return model.Element{}, rev, err
	}
	return result, rev, nil
}

func (e *Engine) Create(ctx context.Context, in model.CreateInput, expected *model.Revision) (model.Element, model.Revision, error) {
	var result model.Element
	rev, err := e.write(ctx, expected, func(s *model.BoardState, _ BlobStore) error {
		if !model.ValidType(in.Type) || strings.TrimSpace(in.Title) == "" {
			return invalid("valid type and title required")
		}
		if in.Priority == "" {
			in.Priority = model.PriorityMedium
		}
		if !model.ValidPriority(in.Priority) {
			return invalid("invalid priority")
		}
		if len(s.Elements) >= model.MaxElements {
			return model.NewError(model.ErrPayloadTooLarge, "element limit reached")
		}
		if s.Counters == nil {
			s.Counters = map[string]uint64{}
		}
		if s.Counters[in.Type] >= 99999999 {
			return invalid("ID counter exhausted")
		}
		n := s.Counters[in.Type] + 1
		id := fmt.Sprintf("%s-%03d", key(in.Type), n)
		if _, err := lookup(s, id); err == nil {
			return model.NewError(model.ErrAlreadyExists, id)
		}
		now := e.now().UTC()
		el := model.Element{
			ID: id, Type: in.Type, Title: in.Title,
			Description: in.Description, AcceptanceCriteria: in.AcceptanceCriteria,
			Status: model.StatusOpen, Priority: in.Priority, ParentID: key(in.ParentID),
			Repo: in.Repo, Labels: model.NormalizeLabels(in.Labels), CreatedAt: now, UpdatedAt: now,
		}
		for _, text := range in.Checklist {
			if strings.TrimSpace(text) == "" {
				return invalid("empty checklist item")
			}
			el.Checklist = append(el.Checklist, model.ChecklistItem{Text: text})
		}
		for _, dep := range in.BlockedBy {
			el.BlockedBy = append(el.BlockedBy, key(dep))
		}
		el.BlockedBy = model.UniqueSorted(el.BlockedBy)
		s.Elements = append(s.Elements, el)
		if err := newGraph(s).validate(); err != nil {
			return err
		}
		s.Counters[in.Type] = n
		result = el
		return nil
	})
	if err != nil {
		return model.Element{}, rev, err
	}
	return result, rev, nil
}

func set(dst *string, v *string) {
	if v != nil {
		*dst = *v
	}
}

func (e *Engine) Update(ctx context.Context, id string, p model.UpdatePatch, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(s *model.BoardState, el *model.Element) error {
		oldStatus := el.Status
		set(&el.Title, p.Title)
		set(&el.Description, p.Description)
		set(&el.AcceptanceCriteria, p.AcceptanceCriteria)
		set(&el.Status, p.Status)
		set(&el.Priority, p.Priority)
		set(&el.Repo, p.Repo)
		set(&el.Assignee, p.Assignee)
		set(&el.Branch, p.Branch)
		set(&el.CommitSHA, p.CommitSHA)
		if strings.TrimSpace(el.Title) == "" || !model.ValidStatus(el.Status) || !model.ValidPriority(el.Priority) {
			return invalid("invalid title, status, or priority")
		}
		if p.ParentID != nil {
			el.ParentID = key(*p.ParentID)
			if err := newGraph(s).validate(); err != nil {
				return err
			}
		}
		if oldStatus != el.Status && (el.Status == model.StatusInProgress || el.Status == model.StatusReview ||
			el.Status == model.StatusDone) && newGraph(s).blocked(el) {
			return blockedError(el)
		}
		labels := model.NormalizeLabels(append(el.Labels, p.AddLabels...))
		remove := model.NormalizeLabels(p.RemoveLabels)
		el.Labels = slices.DeleteFunc(labels, func(l string) bool { return slices.Contains(remove, l) })
		if p.Note != nil {
			if strings.TrimSpace(*p.Note) == "" {
				return invalid("note text required")
			}
			el.Notes = append(el.Notes, model.Note{
				ID:        fmt.Sprintf("N-%03d", len(el.Notes)+1),
				Author:    p.NoteAuthor,
				Text:      *p.Note,
				CreatedAt: e.now().UTC(),
			})
		}
		return nil
	})
}

func (e *Engine) Delete(ctx context.Context, id string, expected *model.Revision) (model.Revision, error) {
	return e.write(ctx, expected, func(s *model.BoardState, b BlobStore) error {
		el, err := lookup(s, id)
		if err != nil {
			return err
		}
		g := newGraph(s)
		refs := model.UniqueSorted(append(slices.Clone(g.children[key(id)]), g.dependents[key(id)]...))
		if len(refs) > 0 {
			return model.ErrorWithDetails(model.ErrDependencyConflict, "referenced by "+strings.Join(refs, ", "), map[string]any{"blocking_ids": refs})
		}
		for _, r := range el.Resources {
			if r.Kind == model.ResourceKindFile {
				if err := b.DeleteBlob(ctx, el.ID, r.Name); err != nil {
					return err
				}
			}
		}
		s.Elements = slices.DeleteFunc(s.Elements, func(el model.Element) bool { return strings.EqualFold(el.ID, id) })
		return nil
	})
}

func (e *Engine) Link(ctx context.Context, id, dep string, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(s *model.BoardState, el *model.Element) error {
		el.BlockedBy = model.UniqueSorted(append(el.BlockedBy, key(dep)))
		return newGraph(s).validate()
	})
}

func (e *Engine) Unlink(ctx context.Context, id, dep string, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(s *model.BoardState, el *model.Element) error {
		if _, err := lookup(s, dep); err != nil {
			return err
		}
		if strings.EqualFold(el.ID, dep) {
			return model.NewError(model.ErrDependencyCycle, "cannot unlink a self-dependency")
		}
		el.BlockedBy = slices.DeleteFunc(el.BlockedBy, func(s string) bool { return strings.EqualFold(s, dep) })
		g := newGraph(s)
		if err := g.validate(); err != nil {
			return err
		}
		return g.checkAncestry(key(id), key(dep))
	})
}

func blockedError(el *model.Element) error {
	return model.NewError(model.ErrBlocked, el.ID+" has unfinished blockers")
}

func owner(el *model.Element, assignee string) error {
	if assignee != "" && el.Assignee != "" && el.Assignee != assignee {
		return model.ErrorWithDetails(model.ErrAlreadyClaimed, el.ID+" already assigned", map[string]any{"current_assignee": el.Assignee})
	}
	return nil
}

func (e *Engine) note(el *model.Element, author, text string) {
	el.Notes = append(el.Notes, model.Note{ID: fmt.Sprintf("N-%03d", len(el.Notes)+1), Author: author, Text: text, CreatedAt: e.now().UTC()})
}

func (e *Engine) Claim(ctx context.Context, id string, in model.ClaimInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(s *model.BoardState, el *model.Element) error {
		if strings.TrimSpace(in.Assignee) == "" {
			return invalid("assignee required")
		}
		if model.IsTerminal(el.Status) {
			return model.NewError(model.ErrDependencyConflict, "cannot claim a terminal element")
		}
		if newGraph(s).blocked(el) {
			return blockedError(el)
		}
		if err := owner(el, in.Assignee); err != nil {
			return err
		}
		el.Assignee = in.Assignee
		if in.Branch != "" {
			el.Branch = in.Branch
		}
		if el.Status == model.StatusOpen || el.Status == model.StatusBlocked {
			el.Status = model.StatusInProgress
		}
		if in.Note != "" {
			e.note(el, in.Assignee, in.Note)
		}
		return nil
	})
}

func (e *Engine) Release(ctx context.Context, id string, in model.ReleaseInput, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(_ *model.BoardState, el *model.Element) error {
		if err := owner(el, in.Assignee); err != nil {
			return err
		}
		if in.Status == "" {
			in.Status = model.StatusOpen
		}
		if in.Status != model.StatusOpen && in.Status != model.StatusBlocked {
			return invalid("release status must be open or blocked")
		}
		el.Assignee = ""
		el.Status = in.Status
		if in.Note != "" {
			e.note(el, in.Assignee, in.Note)
		}
		return nil
	})
}

func (e *Engine) AddNote(ctx context.Context, id, author, text string, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(_ *model.BoardState, el *model.Element) error {
		if strings.TrimSpace(text) == "" {
			return invalid("empty note")
		}
		e.note(el, author, text)
		return nil
	})
}

func (e *Engine) ChecklistOp(ctx context.Context, id string, a model.ChecklistAction, expected *model.Revision) (model.Element, model.Revision, error) {
	return e.mutate(ctx, id, expected, func(_ *model.BoardState, el *model.Element) error {
		switch a.Op {
		case "add":
			if strings.TrimSpace(a.Text) == "" {
				return invalid("empty checklist item")
			}
			el.Checklist = append(el.Checklist, model.ChecklistItem{Text: a.Text})
		case "done", "undo", "rm":
			if a.Index < 1 || a.Index > len(el.Checklist) {
				return invalid("checklist index out of range")
			}
			i := a.Index - 1
			if a.Op == "rm" {
				el.Checklist = slices.Delete(el.Checklist, i, i+1)
			} else {
				el.Checklist[i].Done = a.Op == "done"
			}
		default:
			return invalid("unknown checklist operation")
		}
		return nil
	})
}
