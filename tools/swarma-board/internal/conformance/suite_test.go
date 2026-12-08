package conformance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/relux-works/swarma-board/internal/localfs"
	"github.com/relux-works/swarma-board/internal/model"
	"github.com/relux-works/swarma-board/internal/remote"
)

type sharedProvider struct {
	model.DataProvider
}

func (sharedProvider) Close() error { return nil }

type providerFactory func(t *testing.T, project string) model.DataProvider

func allBackends(t *testing.T) []struct {
	name    string
	factory providerFactory
} {
	t.Helper()
	return []struct {
		name    string
		factory providerFactory
	}{
		{
			name: "localfs",
			factory: func(t *testing.T, project string) model.DataProvider {
				t.Helper()
				dir := filepath.Join(t.TempDir(), ".swarma-board")
				s, err := localfs.Init(dir, project)
				if err != nil {
					t.Fatalf("localfs.Init: %v", err)
				}
				t.Cleanup(func() { _ = s.Close() })
				return s
			},
		},
		{
			name: "remote-http",
			factory: func(t *testing.T, project string) model.DataProvider {
				t.Helper()
				base := t.TempDir()
				srv := newServer(t, base, "secret-token", "")
				ts := httptest.NewServer(srv)
				t.Cleanup(ts.Close)
				c, err := remote.NewClient(remote.ClientOptions{
					Endpoint: ts.URL,
					Project:  project,
					Token:    "secret-token",
				})
				if err != nil {
					t.Fatalf("remote.NewClient(http): %v", err)
				}
				if err := c.CreateProject(context.Background(), project); err != nil {
					t.Fatalf("CreateProject: %v", err)
				}
				t.Cleanup(func() { _ = c.Close() })
				return c
			},
		},
		{
			name: "remote-unix",
			factory: func(t *testing.T, project string) model.DataProvider {
				t.Helper()
				base := t.TempDir()
				sockDir, err := os.MkdirTemp("/tmp", "sb-conf-*")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
				sockPath := filepath.Join(sockDir, "board.sock")
				srv := newServer(t, base, "", sockPath)
				ctx, cancel := context.WithCancel(context.Background())
				errCh := make(chan error, 1)
				go func() { errCh <- srv.ListenAndServe(ctx) }()
				t.Cleanup(func() {
					cancel()
					select {
					case <-errCh:
					case <-time.After(3 * time.Second):
					}
				})
				waitForSocket(t, sockPath)
				c, err := remote.NewClient(remote.ClientOptions{
					Endpoint: "unix://" + sockPath,
					Project:  project,
				})
				if err != nil {
					t.Fatalf("remote.NewClient(unix): %v", err)
				}
				if err := c.CreateProject(context.Background(), project); err != nil {
					t.Fatalf("CreateProject(unix): %v", err)
				}
				t.Cleanup(func() { _ = c.Close() })
				return c
			},
		},
	}
}

func newServer(t *testing.T, base, token, sock string) *remote.Server {
	t.Helper()
	var mu sync.Mutex
	stores := map[string]*localfs.Store{}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range stores {
			_ = s.Close()
		}
	})
	srv, err := remote.NewServer(remote.ServerOptions{
		Token:      token,
		Commit:     "test",
		UnixSocket: sock,
		OpenProject: func(projectID string, create bool) (model.DataProvider, error) {
			mu.Lock()
			defer mu.Unlock()
			if s, ok := stores[projectID]; ok {
				if create {
					return nil, model.NewError(model.ErrAlreadyExists, "exists")
				}
				return sharedProvider{s}, nil
			}
			dir := filepath.Join(base, projectID)
			var (
				s   *localfs.Store
				err error
			)
			if create {
				s, err = localfs.Init(dir, projectID)
			} else {
				s, err = localfs.Open(dir)
			}
			if err != nil {
				return nil, err
			}
			stores[projectID] = s
			return sharedProvider{s}, nil
		},
		ListProjects: func() ([]string, error) {
			mu.Lock()
			defer mu.Unlock()
			out := make([]string, 0, len(stores))
			for k := range stores {
				out = append(out, k)
			}
			return out, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv
}

func waitForSocket(t *testing.T, sock string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sock); err == nil {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("unix socket did not appear: %s", sock)
}

func TestUnifiedDataProviderConformance(t *testing.T) {
	for _, b := range allBackends(t) {
		t.Run(b.name, func(t *testing.T) {
			ctx := context.Background()
			p := b.factory(t, "product-app")

			// C1: Info mode/target + CRUD + multi-repo hierarchy + notes + checklist
			info, err := p.Info(ctx)
			if err != nil {
				t.Fatalf("info: %v", err)
			}
			wantMode := "remote"
			if b.name == "localfs" {
				wantMode = "local"
			}
			if info.Mode != wantMode || info.Target == "" {
				t.Fatalf("info mode=%q target=%q, want mode=%q non-empty target", info.Mode, info.Target, wantMode)
			}
			if wantMode == "remote" && (info.Target[0] == '/' || info.Target == "") {
				t.Fatalf("remote info leaked filesystem target: %q", info.Target)
			}
			epic, _, err := p.Create(ctx, model.CreateInput{Type: model.TypeEpic, Title: "Todo App", Priority: model.PriorityHigh}, nil)
			if err != nil {
				t.Fatalf("create epic: %v", err)
			}
			t1, _, err := p.Create(ctx, model.CreateInput{
				Type: model.TypeTask, Title: "REST API", ParentID: epic.ID, Repo: "backend", Priority: model.PriorityCritical,
				Checklist: []string{"GET /todos", "POST /todos"},
			}, nil)
			if err != nil {
				t.Fatalf("create backend task: %v", err)
			}
			t2, _, err := p.Create(ctx, model.CreateInput{
				Type: model.TypeTask, Title: "UI List", ParentID: epic.ID, Repo: "frontend", Priority: model.PriorityHigh,
				BlockedBy: []string{t1.ID},
			}, nil)
			if err != nil {
				t.Fatalf("create frontend task: %v", err)
			}
			t3, rev, err := p.Create(ctx, model.CreateInput{
				Type: model.TypeTask, Title: "Static CSS theme", ParentID: epic.ID, Repo: "frontend", Priority: model.PriorityLow,
			}, nil)
			if err != nil {
				t.Fatalf("create parallel task: %v", err)
			}

			// C2: Blocked guard, cycle rejection, delete guard
			if _, _, err := p.Claim(ctx, t2.ID, model.ClaimInput{Assignee: "fe-worker"}, nil); model.ExitCode(err) != 4 {
				t.Fatalf("expected exit 4 blocked claim on %s, got %v", t2.ID, err)
			}
			if _, _, err := p.Link(ctx, t1.ID, t2.ID, nil); model.ExitCode(err) != 4 {
				t.Fatalf("expected cycle rejection exit 4, got %v", err)
			}
			if _, err := p.Delete(ctx, t1.ID, nil); model.ExitCode(err) != 4 {
				t.Fatalf("expected delete conflict on referenced blocker, got %v", err)
			}

			// C3: Frontier ordering + Plan phases + Critical path
			frontier, _, err := p.Frontier(ctx, model.FrontierOptions{})
			if err != nil {
				t.Fatalf("frontier: %v", err)
			}
			if len(frontier) != 2 || frontier[0].Element.ID != t1.ID || !frontier[0].OnCriticalPath || frontier[1].Element.ID != t3.ID {
				t.Fatalf("unexpected frontier: %+v", frontier)
			}
			feFrontier, _, err := p.Frontier(ctx, model.FrontierOptions{Repo: "frontend"})
			if err != nil || len(feFrontier) != 1 || feFrontier[0].Element.ID != t3.ID {
				t.Fatalf("unexpected frontend frontier: %+v err=%v", feFrontier, err)
			}
			plan, _, err := p.Plan(ctx, model.PlanOptions{Active: true})
			if err != nil || !plan.Usable || plan.TotalElements != 3 || plan.TotalPhases != 2 || len(plan.CriticalPath) != 2 {
				t.Fatalf("unexpected plan: %+v err=%v", plan, err)
			}

			// C4: CAS revision conflict + concurrent atomic Claim race
			stale := rev - 1
			if _, _, err := p.AddNote(ctx, t1.ID, "lead", "stale write", &stale); model.ExitCode(err) != 4 {
				t.Fatalf("expected revision_conflict exit 4, got %v", err)
			}
			var wins atomic.Int32
			var conflicts atomic.Int32
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				worker := fmt.Sprintf("worker-%d", i)
				go func() {
					defer wg.Done()
					_, _, err := p.Claim(ctx, t1.ID, model.ClaimInput{Assignee: worker, Branch: "feat/" + worker}, nil)
					if err == nil {
						wins.Add(1)
					} else if me, ok := model.AsError(err); ok && (me.Code == model.ErrAlreadyClaimed || me.Code == model.ErrRevisionConflict) {
						conflicts.Add(1)
					} else {
						t.Errorf("unexpected claim error for %s: %v", worker, err)
					}
				}()
			}
			wg.Wait()
			if wins.Load() != 1 || conflicts.Load() != 7 {
				t.Fatalf("concurrent claim race failed: wins=%d conflicts=%d", wins.Load(), conflicts.Load())
			}

			// C5: Resource file blob (nested path + SHA-256) + link + traversal refusal
			payload := []byte(`{"endpoints":["GET /todos","POST /todos"]}`)
			wantHash := sha256.Sum256(payload)
			res, _, err := p.AttachResource(ctx, epic.ID, model.ResourceInput{
				Name: "contracts/api.json", Kind: model.ResourceKindFile, Description: "API contract",
			}, bytes.NewReader(payload), nil)
			if err != nil || res.SHA256 != hex.EncodeToString(wantHash[:]) {
				t.Fatalf("attach file resource: res=%+v err=%v", res, err)
			}
			if _, _, err := p.AttachResource(ctx, epic.ID, model.ResourceInput{
				Name: "../escape.txt", Kind: model.ResourceKindFile,
			}, bytes.NewReader([]byte("nope")), nil); model.ExitCode(err) != 2 {
				t.Fatalf("expected traversal rejection exit 2, got %v", err)
			}
			gotRes, rc, err := p.ReadResource(ctx, epic.ID, "contracts/api.json")
			if err != nil {
				t.Fatalf("read resource: %v", err)
			}
			gotBytes, _ := io.ReadAll(rc)
			_ = rc.Close()
			if !bytes.Equal(gotBytes, payload) || gotRes.Description != "API contract" {
				t.Fatalf("resource round-trip mismatch: %q %+v", gotBytes, gotRes)
			}
			if _, _, err := p.AttachResource(ctx, epic.ID, model.ResourceInput{
				Name: "spec-link", Kind: model.ResourceKindLink, URI: "https://example.com/spec",
			}, nil, nil); err != nil {
				t.Fatalf("attach link resource: %v", err)
			}

			// Complete t1 -> t2 unblocks
			done := model.StatusDone
			sha := "deadbeef"
			if _, _, err := p.Update(ctx, t1.ID, model.UpdatePatch{Status: &done, CommitSHA: &sha}, nil); err != nil {
				t.Fatalf("mark t1 done: %v", err)
			}
			if _, _, err := p.Claim(ctx, t2.ID, model.ClaimInput{Assignee: "fe-worker", Branch: "feat/ui"}, nil); err != nil {
				t.Fatalf("claim unblocked t2: %v", err)
			}

			// Diagnose + Export/Import round-trip
			diag, err := p.Diagnose(ctx)
			if err != nil || !diag.Healthy {
				t.Fatalf("expected healthy diagnose, got %+v err=%v", diag, err)
			}
			snap, err := p.Export(ctx)
			if err != nil || len(snap.Elements) != 4 || len(snap.Blobs) != 1 {
				t.Fatalf("unexpected snapshot: elems=%d blobs=%d err=%v", len(snap.Elements), len(snap.Blobs), err)
			}
			p2 := b.factory(t, "product-app-copy")
			snap.Project = "product-app-copy"
			if _, err := p2.Import(ctx, snap, nil); err != nil {
				t.Fatalf("import snapshot: %v", err)
			}
			_, rc2, err := p2.ReadResource(ctx, epic.ID, "contracts/api.json")
			if err != nil {
				t.Fatalf("read imported blob: %v", err)
			}
			b2, _ := io.ReadAll(rc2)
			_ = rc2.Close()
			if !bytes.Equal(b2, payload) {
				t.Fatalf("imported blob mismatch: %q", b2)
			}
		})
	}
}
