// Package cli implements the swarma-board command line over injected providers.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/relux-works/swarma-board/internal/model"
)

type Discovery struct {
	Kind, Store, Project, ConfigFile, WorktreeRoot string
}

type RemoteProvider interface {
	model.DataProvider
	ServerVersion(ctx context.Context) (model.ServerVersion, error)
	ListProjects(ctx context.Context) ([]string, error)
	CreateProject(ctx context.Context, project string) error
}

type Options struct {
	Commit     string
	CWD        string
	Env        func(string) string
	In         io.Reader
	Out, Err   io.Writer
	OpenLocal  func(dir string) (model.DataProvider, error)
	InitLocal  func(dir, project string) (model.DataProvider, error)
	Discover   func(cwd string) (Discovery, error)
	OpenRemote func(endpoint, project, token string) (RemoteProvider, error)
}

// Run executes one command and returns its model exit code.
func Run(ctx context.Context, args []string, opts Options) int {
	if opts.Env == nil {
		opts.Env = os.Getenv
	}
	if opts.In == nil {
		opts.In = os.Stdin
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	if opts.Err == nil {
		opts.Err = os.Stderr
	}

	inv, err := parse(args)
	s := commandRun{Options: opts, invocation: inv, output: output{opts.Out, inv.global.enabled("json")}}
	if err == nil {
		err = s.run(ctx)
	}
	if err != nil {
		printError(opts.Err, s.output.json, err)
	}
	return model.ExitCode(err)
}

type commandRun struct {
	Options
	invocation
	output
	expected *model.Revision
}

func (s *commandRun) run(ctx context.Context) (err error) {
	if s.global.enabled("help") || s.command == "" {
		return printHelp(s.Out, s.command)
	}
	if raw := s.global.valuePtr("if-match"); raw != nil {
		value := *raw
		if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
			value = value[1 : len(value)-1]
		}
		n, err := strconv.ParseUint(strings.TrimPrefix(value, "rev-"), 10, 64)
		if err != nil {
			return invalid("invalid --if-match revision %q", *raw)
		}
		revision := model.Revision(n)
		s.expected = &revision
	}
	if err := s.validate(); err != nil {
		return err
	}

	switch s.command {
	case "version":
		if !s.flags.enabled("remote") {
			return s.clientVersion()
		}
	case "init":
		return s.init(ctx)
	}

	store, project, err := s.target()
	if err != nil {
		return err
	}
	if s.command == "version" {
		remote, openErr := s.remote(store, project, false)
		if openErr != nil {
			return openErr
		}
		defer closeProvider(remote, &err)
		version, err := remote.ServerVersion(ctx)
		if err != nil {
			return err
		}
		return s.serverVersion(version)
	}
	provider, err := s.open(store, project)
	if err != nil {
		return err
	}
	defer closeProvider(provider, &err)
	return s.execute(ctx, provider)
}

func (s *commandRun) setting(flag, env string) string {
	if value := s.global.valuePtr(flag); value != nil {
		return *value
	}
	return s.Env(env)
}

func (s *commandRun) target() (store, project string, err error) {
	store = s.setting("store", "SWARMA_BOARD_STORE")
	project = s.setting("project", "SWARMA_BOARD_PROJECT")
	if store == "" && s.Discover != nil {
		discovered, err := s.Discover(s.cwd())
		if err != nil {
			return "", "", err
		}
		store = discovered.Store
		if s.global.valuePtr("project") == nil && project == "" {
			project = discovered.Project
		}
	}
	if store == "" {
		return "", "", invalid("no board found; run init or set --store")
	}
	return store, project, nil
}

func (s *commandRun) open(store, project string) (model.DataProvider, error) {
	if remoteStore(store) {
		return s.remote(store, project, true)
	}
	if s.OpenLocal == nil {
		return nil, model.NewError(model.ErrUnavailable, "local provider is unavailable")
	}
	return s.OpenLocal(s.localPath(store))
}

func (s *commandRun) remote(store, project string, requireProject bool) (RemoteProvider, error) {
	if !remoteStore(store) {
		return nil, invalid("a remote store is required")
	}
	if (requireProject || project != "") && !model.ValidProjectID(project) {
		return nil, invalid("set --project to a valid project ID")
	}
	if s.OpenRemote == nil {
		return nil, model.NewError(model.ErrUnavailable, "remote provider is unavailable")
	}
	return s.OpenRemote(store, project, s.setting("token", "SWARMA_BOARD_TOKEN"))
}

func remoteStore(store string) bool {
	return strings.HasPrefix(store, "http://") || strings.HasPrefix(store, "https://") || strings.HasPrefix(store, "unix://")
}

func (s *commandRun) cwd() string {
	if s.CWD != "" {
		return s.CWD
	}
	return "."
}

func (s *commandRun) localPath(name string) string {
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(s.cwd(), name)
}

func closeProvider(provider model.DataProvider, commandErr *error) {
	if err := provider.Close(); *commandErr == nil && err != nil {
		*commandErr = fmt.Errorf("close board: %w", err)
	}
}

func invalid(message string, args ...any) error {
	return model.NewError(model.ErrInvalidRequest, fmt.Sprintf(message, args...))
}
