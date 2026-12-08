package model

import (
	"context"
	"io"
)

// DataProvider is the single unified contract implemented identically by
// LocalProvider (zero-daemon .swarma-board/ + flock) and RemoteProvider
// (lightweight HTTP / Unix-socket client).
type DataProvider interface {
	Info(ctx context.Context) (BoardInfo, error)

	List(ctx context.Context, filter ListFilter) ([]Element, Revision, error)
	Get(ctx context.Context, id string) (Element, Revision, error)
	Create(ctx context.Context, in CreateInput, expected *Revision) (Element, Revision, error)
	Update(ctx context.Context, id string, patch UpdatePatch, expected *Revision) (Element, Revision, error)
	Delete(ctx context.Context, id string, expected *Revision) (Revision, error)

	Link(ctx context.Context, blockedID, blockerID string, expected *Revision) (Element, Revision, error)
	Unlink(ctx context.Context, blockedID, blockerID string, expected *Revision) (Element, Revision, error)

	Claim(ctx context.Context, id string, in ClaimInput, expected *Revision) (Element, Revision, error)
	Release(ctx context.Context, id string, in ReleaseInput, expected *Revision) (Element, Revision, error)
	AddNote(ctx context.Context, id, author, text string, expected *Revision) (Element, Revision, error)
	ChecklistOp(ctx context.Context, id string, action ChecklistAction, expected *Revision) (Element, Revision, error)

	AttachResource(ctx context.Context, elementID string, in ResourceInput, content io.Reader, expected *Revision) (Resource, Revision, error)
	ListResources(ctx context.Context, elementID string) ([]Resource, Revision, error)
	ReadResource(ctx context.Context, elementID, name string) (Resource, io.ReadCloser, error)
	RemoveResource(ctx context.Context, elementID, name string, expected *Revision) (Revision, error)

	Plan(ctx context.Context, opts PlanOptions) (Plan, Revision, error)
	Frontier(ctx context.Context, opts FrontierOptions) ([]FrontierItem, Revision, error)
	Diagnose(ctx context.Context) (DiagnoseReport, error)

	Export(ctx context.Context) (Snapshot, error)
	Import(ctx context.Context, snap Snapshot, expected *Revision) (Revision, error)

	Close() error
}
