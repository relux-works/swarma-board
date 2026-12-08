package localfs

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/relux-works/swarma-board/internal/model"
)

type Discovery struct{ Kind, Store, Project, ConfigFile, WorktreeRoot string }

func isRemoteStore(s string) bool {
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") || strings.HasPrefix(s, "unix://")
}

func resolve(dir, path string) string {
	if isRemoteStore(path) {
		return path
	}
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(dir, path)
}

func findBoard(start string) (Discovery, error) {
	for dir := start; ; dir = filepath.Dir(dir) {
		config := filepath.Join(dir, ".swarma-board.json")
		data, err := os.ReadFile(config)
		if err == nil {
			var c struct {
				Store   string `json:"store"`
				Project string `json:"project"`
			}
			if err = json.Unmarshal(data, &c); err != nil {
				return Discovery{}, err
			}
			storeVal := strings.TrimSpace(c.Store)
			if storeVal == "" {
				return Discovery{}, model.NewError(model.ErrInvalidRequest, "config requires a store path")
			}
			kind := "config"
			if isRemoteStore(storeVal) {
				kind = "remote"
			}
			return Discovery{Kind: kind, Store: resolve(dir, storeVal), Project: c.Project, ConfigFile: config}, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return Discovery{}, err
		}
		store := filepath.Join(dir, ".swarma-board")
		data, err = os.ReadFile(filepath.Join(store, "board.json"))
		if err == nil {
			var header struct {
				Project string `json:"project"`
			}
			if err = json.Unmarshal(data, &header); err != nil {
				return Discovery{}, err
			}
			return Discovery{Kind: "store", Store: store, Project: header.Project}, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return Discovery{}, err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return Discovery{}, nil
}

func Discover(cwd string) (Discovery, error) {
	start, err := filepath.Abs(cwd)
	if err != nil {
		return Discovery{}, err
	}
	if d, err := findBoard(start); err != nil || d.Kind != "" {
		return d, err
	}
	for dir := start; ; dir = filepath.Dir(dir) {
		path := filepath.Join(dir, ".git")
		info, err := os.Lstat(path)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Discovery{}, err
		}
		if err == nil {
			if !info.Mode().IsRegular() {
				break
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return Discovery{}, err
			}
			line, ok := strings.CutPrefix(strings.TrimSpace(string(data)), "gitdir:")
			if !ok || strings.TrimSpace(line) == "" {
				break
			}
			gitDir := resolve(dir, strings.TrimSpace(line))
			data, err = os.ReadFile(filepath.Join(gitDir, "commondir"))
			var common string
			switch {
			case err == nil:
				common = resolve(gitDir, strings.TrimSpace(string(data)))
			case !errors.Is(err, fs.ErrNotExist):
				return Discovery{}, err
			case filepath.Base(filepath.Dir(gitDir)) == "worktrees":
				common = filepath.Dir(filepath.Dir(gitDir))
			default:
				return Discovery{}, nil
			}
			main := filepath.Dir(common)
			d, err := findBoard(main)
			if d.Kind != "" {
				d.WorktreeRoot = dir
			}
			return d, err
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return Discovery{}, nil
}
