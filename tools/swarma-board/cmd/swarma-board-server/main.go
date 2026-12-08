package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"

	"github.com/relux-works/swarma-board/internal/localfs"
	"github.com/relux-works/swarma-board/internal/model"
	"github.com/relux-works/swarma-board/internal/remote"
)

var commit = "dev"

type sharedProvider struct {
	model.DataProvider
}

func (sharedProvider) Close() error { return nil }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	os.Exit(run(ctx, os.Args[1:]))
}

func run(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("swarma-board-server", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)

	dataDir := fs.String("data-dir", envOr("SWARMA_BOARD_DATA_DIR", ""), "directory holding per-project board stores (required)")
	listen := fs.String("listen", envOr("SWARMA_BOARD_LISTEN", ""), "TCP listen address (e.g. 127.0.0.1:8080)")
	unixSock := fs.String("unix-socket", envOr("SWARMA_BOARD_UNIX_SOCKET", ""), "Unix domain socket path (mode 0600)")
	token := fs.String("token", envOr("SWARMA_BOARD_TOKEN", ""), "optional bearer token (required for non-loopback --listen)")
	showVersion := fs.Bool("version", false, "print version and exit")

	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Printf("swarma-board-server %s\n", commit)
		return 0
	}
	if strings.TrimSpace(*dataDir) == "" {
		fmt.Fprintln(os.Stderr, "error: --data-dir (or SWARMA_BOARD_DATA_DIR) is required")
		return 2
	}
	if strings.TrimSpace(*listen) == "" && strings.TrimSpace(*unixSock) == "" {
		*listen = "127.0.0.1:8080"
	}
	absData, err := filepath.Abs(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: invalid --data-dir: %v\n", err)
		return 2
	}
	if err := os.MkdirAll(absData, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "error: create data-dir: %v\n", err)
		return 1
	}

	var mu sync.Mutex
	stores := make(map[string]*localfs.Store)
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, s := range stores {
			_ = s.Close()
		}
	}()

	openProject := func(projectID string, create bool) (model.DataProvider, error) {
		if !model.ValidProjectID(projectID) {
			return nil, model.NewError(model.ErrInvalidRequest, "invalid project id")
		}
		mu.Lock()
		defer mu.Unlock()
		if existing, ok := stores[projectID]; ok {
			if create {
				return nil, model.NewError(model.ErrAlreadyExists, "project already exists")
			}
			return sharedProvider{existing}, nil
		}
		dir := filepath.Join(absData, projectID)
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
	}

	listProjects := func() ([]string, error) {
		entries, err := os.ReadDir(absData)
		if err != nil {
			return nil, model.NewError(model.ErrStorageError, err.Error())
		}
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			if !e.IsDir() || !model.ValidProjectID(e.Name()) {
				continue
			}
			if _, err := os.Stat(filepath.Join(absData, e.Name(), "board.json")); err == nil {
				out = append(out, e.Name())
			}
		}
		sort.Strings(out)
		return out, nil
	}

	srv, err := remote.NewServer(remote.ServerOptions{
		OpenProject:  openProject,
		ListProjects: listProjects,
		Token:        *token,
		Commit:       commit,
		ListenAddr:   strings.TrimSpace(*listen),
		UnixSocket:   strings.TrimSpace(*unixSock),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return model.ExitCode(err)
	}
	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
