package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/relux-works/swarma-board/internal/model"
)

func (s *commandRun) attachFile(ctx context.Context, p model.DataProvider) error {
	in := model.ResourceInput{
		Kind: model.ResourceKindFile, Name: s.flags.value("name"), Description: s.flags.value("desc"),
	}
	content := s.flags.valuePtr("content")
	stdin := s.flags.enabled("stdin")
	hasFile := len(s.args) == 2
	if (content != nil && stdin) || (hasFile && (content != nil || stdin)) {
		return invalid("choose one resource source: file-path, --content, or --stdin")
	}
	if !hasFile && content == nil && !stdin {
		return invalid("provide a file-path, --content, or --stdin")
	}
	if hasFile && s.flags.valuePtr("name") == nil {
		in.Name = filepath.Base(s.args[1])
	}
	if err := model.ValidateResourceName(in.Name); err != nil {
		return err
	}

	var reader io.Reader
	switch {
	case stdin:
		reader = s.In
	case content != nil:
		reader = strings.NewReader(*content)
	case hasFile:
		file, err := os.Open(s.localPath(s.args[1]))
		if err != nil {
			return err
		}
		defer file.Close()
		reader = file
	}
	return s.resource(p.AttachResource(ctx, s.args[0], in, reader, s.expected))
}

func (s *commandRun) attachLink(ctx context.Context, p model.DataProvider) error {
	uri := strings.TrimSpace(s.args[1])
	if err := model.ValidateLinkURI(uri); err != nil {
		return err
	}
	name := s.flags.value("name")
	if s.flags.valuePtr("name") == nil {
		name = linkName(uri)
	}
	if err := model.ValidateResourceName(name); err != nil {
		return err
	}
	return s.resource(p.AttachResource(ctx, s.args[0], model.ResourceInput{
		Name: name, Kind: model.ResourceKindLink, URI: uri, Description: s.flags.value("desc"),
	}, nil, s.expected))
}

func linkName(uri string) string {
	if strings.Contains(uri, "://") {
		parsed, err := url.Parse(uri)
		if err == nil {
			uri = parsed.Path
		}
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, path.Base(uri))
	name = strings.Trim(name, ".-_")
	if len(name) > 255 {
		name = name[:255]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
	}
	if name == "" {
		return "link"
	}
	return name
}

func (s *commandRun) getResource(ctx context.Context, p model.DataProvider) error {
	name := s.args[1]
	if err := model.ValidateResourceName(name); err != nil {
		return err
	}
	dest := s.flags.valuePtr("o")
	if dest != nil && *dest == "" {
		return invalid("-o requires a file path")
	}
	resource, content, err := p.ReadResource(ctx, s.args[0], name)
	if err != nil {
		return err
	}
	if content == nil {
		return model.NewError(model.ErrInvalidResource, "resource does not contain file bytes")
	}
	defer func() {
		if content != nil {
			content.Close()
		}
	}()
	copyContent := func(out io.Writer) error {
		_, copyErr := io.Copy(out, content)
		closeErr := content.Close()
		content = nil
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	}
	if dest == nil || *dest == "-" {
		return copyContent(s.Out)
	}
	if err := writeFile(s.localPath(*dest), func(file *os.File) error {
		return copyContent(file)
	}); err != nil {
		return err
	}
	return s.downloaded(*dest, resource)
}

func (s *commandRun) importSnapshot(ctx context.Context, p model.DataProvider) error {
	var reader io.Reader = s.In
	if s.args[0] != "-" {
		file, err := os.Open(s.localPath(s.args[0]))
		if err != nil {
			return err
		}
		defer file.Close()
		reader = file
	}
	decoder := json.NewDecoder(reader)
	var snapshot *model.Snapshot
	if err := decoder.Decode(&snapshot); err != nil {
		return invalid("invalid snapshot JSON: %v", err)
	}
	if snapshot == nil {
		return invalid("snapshot must be a JSON object")
	}
	if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return invalid("expected one snapshot JSON object")
	}
	return s.revision(p.Import(ctx, *snapshot, s.expected))
}

// Publish complete files only, including when copying fails partway through.
func writeFile(path string, write func(*os.File) error) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".swarma-board-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	err = write(file)
	closeErr := file.Close()
	if err != nil {
		return fmt.Errorf("write %q: %w", path, err)
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}
