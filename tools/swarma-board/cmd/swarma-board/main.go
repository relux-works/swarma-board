package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/relux-works/swarma-board/internal/cli"
	"github.com/relux-works/swarma-board/internal/localfs"
	"github.com/relux-works/swarma-board/internal/model"
	"github.com/relux-works/swarma-board/internal/remote"
)

var commit = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cwd, _ := os.Getwd()
	code := cli.Run(ctx, os.Args[1:], cli.Options{
		Commit: commit,
		CWD:    cwd,
		Env:    os.Getenv,
		In:     os.Stdin,
		Out:    os.Stdout,
		Err:    os.Stderr,
		OpenLocal: func(dir string) (model.DataProvider, error) {
			return localfs.Open(dir)
		},
		InitLocal: func(dir, project string) (model.DataProvider, error) {
			return localfs.Init(dir, project)
		},
		Discover: func(dir string) (cli.Discovery, error) {
			d, err := localfs.Discover(dir)
			if err != nil {
				return cli.Discovery{}, err
			}
			return cli.Discovery{
				Kind:         d.Kind,
				Store:        d.Store,
				Project:      d.Project,
				ConfigFile:   d.ConfigFile,
				WorktreeRoot: d.WorktreeRoot,
			}, nil
		},
		OpenRemote: func(endpoint, project, token string) (cli.RemoteProvider, error) {
			return remote.NewClient(remote.ClientOptions{
				Endpoint: endpoint,
				Project:  project,
				Token:    token,
			})
		},
	})
	os.Exit(code)
}
