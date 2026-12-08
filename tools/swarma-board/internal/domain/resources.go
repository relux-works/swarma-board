package domain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/relux-works/swarma-board/internal/model"
)

func bounded(r io.Reader) ([]byte, error) {
	if r == nil {
		return nil, model.NewError(model.ErrInvalidResource, "file content required")
	}
	data, err := io.ReadAll(io.LimitReader(r, model.MaxResourceBytes+1))
	if err == nil && len(data) > model.MaxResourceBytes {
		return nil, model.NewError(model.ErrPayloadTooLarge, "resource exceeds size limit")
	}
	return data, err
}

func readBytes(ctx context.Context, b BlobStore, id, name string) ([]byte, error) {
	r, err := b.ReadBlob(ctx, id, name)
	if err != nil {
		return nil, err
	}
	data, err := bounded(r)
	return data, errors.Join(err, r.Close())
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Backends with only the basic interface perform blob changes inside Update.
// Retain before-images so a failed callback or metadata commit can unwind them.
type undoBlobs struct {
	BlobStore
	undo []func(context.Context) error
}

func (u *undoBlobs) remember(ctx context.Context, id, name string) error {
	has, err := u.HasBlob(ctx, id, name)
	if err != nil {
		return err
	}
	if !has {
		u.undo = append(u.undo, func(ctx context.Context) error { return u.BlobStore.DeleteBlob(ctx, id, name) })
		return nil
	}
	data, err := readBytes(ctx, u.BlobStore, id, name)
	if err != nil {
		return err
	}
	u.undo = append(u.undo, func(ctx context.Context) error { return u.BlobStore.WriteBlob(ctx, id, name, data) })
	return nil
}

func (u *undoBlobs) WriteBlob(ctx context.Context, id, name string, data []byte) error {
	if err := u.remember(ctx, id, name); err != nil {
		return err
	}
	return u.BlobStore.WriteBlob(ctx, id, name, data)
}

func (u *undoBlobs) DeleteBlob(ctx context.Context, id, name string) error {
	if err := u.remember(ctx, id, name); err != nil {
		return err
	}
	return u.BlobStore.DeleteBlob(ctx, id, name)
}

func (u *undoBlobs) rollback(ctx context.Context) error {
	var err error
	for i := len(u.undo) - 1; i >= 0; i-- {
		err = errors.Join(err, u.undo[i](context.WithoutCancel(ctx)))
	}
	u.undo = nil
	return err
}

func (e *Engine) writeBasic(ctx context.Context, expected *model.Revision, fn func(*model.BoardState, BlobStore) error) (model.Revision, error) {
	u := &undoBlobs{BlobStore: e.backend}
	rev, err := e.backend.Update(ctx, expected, func(s *model.BoardState) error {
		if err := fn(s, u); err != nil {
			return errors.Join(err, u.rollback(ctx))
		}
		return nil
	})
	if err != nil {
		return rev, errors.Join(err, u.rollback(ctx))
	}
	return rev, nil
}

func resourceIndex(el *model.Element, name string) int {
	return slices.IndexFunc(el.Resources, func(r model.Resource) bool { return r.Name == name })
}

func (e *Engine) AttachResource(ctx context.Context, id string, in model.ResourceInput, content io.Reader, expected *model.Revision) (model.Resource, model.Revision, error) {
	if err := model.ValidateResourceName(in.Name); err != nil {
		return model.Resource{}, 0, err
	}
	var data []byte
	res := model.Resource{Name: in.Name, Kind: in.Kind, Description: in.Description, CreatedAt: e.now().UTC()}
	switch in.Kind {
	case model.ResourceKindFile:
		var err error
		data, err = bounded(content)
		if err != nil {
			return model.Resource{}, 0, err
		}
		res.Size = int64(len(data))
		res.SHA256 = digest(data)
	case model.ResourceKindLink:
		if err := model.ValidateLinkURI(in.URI); err != nil {
			return model.Resource{}, 0, err
		}
		res.URI = in.URI
	default:
		return model.Resource{}, 0, model.NewError(model.ErrInvalidResource, "invalid resource kind")
	}
	rev, err := e.write(ctx, expected, func(s *model.BoardState, b BlobStore) error {
		el, err := lookup(s, id)
		if err != nil {
			return err
		}
		i := resourceIndex(el, in.Name)
		if res.Kind == model.ResourceKindFile {
			if err := b.WriteBlob(ctx, el.ID, res.Name, data); err != nil {
				return err
			}
		} else if i >= 0 && el.Resources[i].Kind == model.ResourceKindFile {
			if err := b.DeleteBlob(ctx, el.ID, res.Name); err != nil {
				return err
			}
		}
		if i >= 0 {
			el.Resources[i] = res
		} else {
			el.Resources = append(el.Resources, res)
		}
		el.UpdatedAt = res.CreatedAt
		return nil
	})
	if err != nil {
		return model.Resource{}, rev, err
	}
	return res, rev, nil
}

func (e *Engine) ListResources(ctx context.Context, id string) ([]model.Resource, model.Revision, error) {
	el, rev, err := e.Get(ctx, id)
	return el.Resources, rev, err
}

func (e *Engine) ReadResource(ctx context.Context, id, name string) (model.Resource, io.ReadCloser, error) {
	if err := model.ValidateResourceName(name); err != nil {
		return model.Resource{}, nil, err
	}
	var r io.ReadCloser
	var res model.Resource
	err := e.view(ctx, func(s *model.BoardState, b BlobStore) error {
		el, err := lookup(s, id)
		if err != nil {
			return err
		}
		i := resourceIndex(el, name)
		if i < 0 {
			return missing(name)
		}
		res = el.Resources[i]
		switch res.Kind {
		case model.ResourceKindLink:
			r = io.NopCloser(strings.NewReader(res.URI))
		case model.ResourceKindFile:
			r, err = b.ReadBlob(ctx, el.ID, name)
		default:
			return model.NewError(model.ErrInvalidResource, "unknown resource kind")
		}
		return err
	})
	return res, r, err
}

func (e *Engine) RemoveResource(ctx context.Context, id, name string, expected *model.Revision) (model.Revision, error) {
	if err := model.ValidateResourceName(name); err != nil {
		return 0, err
	}
	return e.write(ctx, expected, func(s *model.BoardState, b BlobStore) error {
		el, err := lookup(s, id)
		if err != nil {
			return err
		}
		i := resourceIndex(el, name)
		if i < 0 {
			return missing(name)
		}
		if el.Resources[i].Kind == model.ResourceKindFile {
			if err := b.DeleteBlob(ctx, el.ID, name); err != nil {
				return err
			}
		}
		el.Resources = slices.Delete(el.Resources, i, i+1)
		el.UpdatedAt = e.now().UTC()
		return nil
	})
}

func (e *Engine) Export(ctx context.Context) (model.Snapshot, error) {
	var snap model.Snapshot
	err := e.view(ctx, func(s *model.BoardState, b BlobStore) error {
		snap = model.Snapshot{Project: s.Project, SchemaVersion: s.SchemaVersion, Revision: s.Revision, Counters: s.Counters, Elements: s.Elements, Blobs: map[string][]byte{}}
		for _, el := range s.Elements {
			for _, r := range el.Resources {
				if r.Kind == model.ResourceKindFile {
					data, err := readBytes(ctx, b, el.ID, r.Name)
					if err != nil {
						return err
					}
					snap.Blobs[key(el.ID)+"/"+r.Name] = data
				}
			}
		}
		return nil
	})
	if err != nil {
		return model.Snapshot{}, err
	}
	return snap, nil
}

func validateSnapshot(snap model.Snapshot) (model.BoardState, error) {
	s := model.BoardState{Project: snap.Project, SchemaVersion: snap.SchemaVersion, Counters: map[string]uint64{}, Elements: slices.Clone(snap.Elements)}
	if !model.ValidProjectID(s.Project) || s.SchemaVersion != model.SchemaVersion {
		return s, invalid("invalid project or schema version")
	}
	if len(s.Elements) > model.MaxElements {
		return s, model.NewError(model.ErrPayloadTooLarge, "element limit exceeded")
	}
	for t, n := range snap.Counters {
		if !model.ValidType(t) || n > 99999999 {
			return s, invalid("invalid counter")
		}
		s.Counters[t] = n
	}
	ids := map[string]bool{}
	files := map[string]bool{}
	for i := range s.Elements {
		el := &s.Elements[i]
		el.ID = key(el.ID)
		el.ParentID = key(el.ParentID)
		prefix, suffix, _ := strings.Cut(el.ID, "-")
		if ids[el.ID] || !model.ValidElementID(el.ID) || !model.ValidType(el.Type) || prefix != key(el.Type) ||
			strings.TrimSpace(el.Title) == "" || !model.ValidStatus(el.Status) || !model.ValidPriority(el.Priority) {
			return s, invalid("invalid or duplicate element: " + el.ID)
		}
		ids[el.ID] = true
		if n, err := strconv.ParseUint(suffix, 10, 64); err == nil {
			s.Counters[el.Type] = max(s.Counters[el.Type], n)
		}
		el.BlockedBy = slices.Clone(el.BlockedBy)
		for j, b := range el.BlockedBy {
			el.BlockedBy[j] = key(b)
		}
		el.BlockedBy = model.UniqueSorted(el.BlockedBy)
		el.Labels = model.NormalizeLabels(el.Labels)
		names := map[string]bool{}
		for _, r := range el.Resources {
			if err := model.ValidateResourceName(r.Name); err != nil {
				return s, err
			}
			if names[r.Name] {
				return s, model.NewError(model.ErrInvalidResource, "duplicate resource: "+r.Name)
			}
			names[r.Name] = true
			switch r.Kind {
			case model.ResourceKindLink:
				if err := model.ValidateLinkURI(r.URI); err != nil {
					return s, err
				}
			case model.ResourceKindFile:
				path := el.ID + "/" + r.Name
				data, ok := snap.Blobs[path]
				if !ok {
					return s, model.NewError(model.ErrInvalidResource, "missing blob: "+path)
				}
				if len(data) > model.MaxResourceBytes {
					return s, model.NewError(model.ErrPayloadTooLarge, path)
				}
				if r.Size != int64(len(data)) || r.SHA256 != digest(data) {
					return s, model.NewError(model.ErrInvalidResource, "blob metadata mismatch: "+path)
				}
				files[path] = true
			default:
				return s, model.NewError(model.ErrInvalidResource, "invalid resource kind")
			}
		}
	}
	if len(files) != len(snap.Blobs) {
		return s, model.NewError(model.ErrInvalidResource, "unexpected snapshot blob")
	}
	return s, newGraph(&s).validate()
}

func (e *Engine) Import(ctx context.Context, snap model.Snapshot, expected *model.Revision) (model.Revision, error) {
	next, err := validateSnapshot(snap)
	if err != nil {
		return 0, err
	}
	return e.write(ctx, expected, func(s *model.BoardState, b BlobStore) error {
		for _, el := range s.Elements {
			for _, r := range el.Resources {
				if r.Kind == model.ResourceKindFile {
					if _, keep := snap.Blobs[key(el.ID)+"/"+r.Name]; !keep {
						if err := b.DeleteBlob(ctx, el.ID, r.Name); err != nil {
							return err
						}
					}
				}
			}
		}
		for _, el := range next.Elements {
			for _, r := range el.Resources {
				if r.Kind == model.ResourceKindFile {
					if err := b.WriteBlob(ctx, el.ID, r.Name, snap.Blobs[el.ID+"/"+r.Name]); err != nil {
						return err
					}
				}
			}
		}
		next.CreatedAt = s.CreatedAt
		next.Revision = s.Revision
		*s = next
		return nil
	})
}
