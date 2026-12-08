package cli

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/relux-works/swarma-board/internal/model"
)

func (s *commandRun) validate() error {
	spec := commands[s.command]
	if s.command == "resource" || len(s.args) < spec.min || len(s.args) > spec.max {
		return invalid("usage: swarma-board %s", spec.usage)
	}
	return nil
}

func (s *commandRun) init(ctx context.Context) (err error) {
	store := s.setting("store", "SWARMA_BOARD_STORE")
	project := s.setting("project", "SWARMA_BOARD_PROJECT")
	if project == "" {
		cwd, err := filepath.Abs(s.cwd())
		if err != nil {
			return err
		}
		project = projectFromDir(cwd)
	}
	if !model.ValidProjectID(project) {
		return invalid("invalid project ID %q", project)
	}

	dir := s.flags.value("dir")
	if remoteStore(store) {
		if s.flags.valuePtr("dir") != nil {
			return invalid("--dir applies to local init only")
		}
		remote, openErr := s.remote(store, project, true)
		if openErr != nil {
			return openErr
		}
		defer closeProvider(remote, &err)
		if err := remote.CreateProject(ctx, project); err != nil {
			return err
		}
		return s.initialized(project, "remote", store)
	}

	if dir == "" {
		dir = store
	}
	if dir == "" {
		dir = ".swarma-board"
	}
	if s.InitLocal == nil {
		return model.NewError(model.ErrUnavailable, "local initialization is unavailable")
	}
	dir = s.localPath(dir)
	local, err := s.InitLocal(dir, project)
	if err != nil {
		return err
	}
	defer closeProvider(local, &err)
	return s.initialized(project, "local", dir)
}

func projectFromDir(dir string) string {
	base := strings.ToLower(filepath.Base(dir))
	id := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			return r
		default:
			return '-'
		}
	}, base)
	id = strings.Trim(id, "_-")
	if len(id) > 64 {
		id = id[:64]
	}
	if id == "" {
		return "board"
	}
	return id
}

func (s *commandRun) execute(ctx context.Context, p model.DataProvider) error {
	f := s.flags
	switch s.command {
	case "info":
		info, err := p.Info(ctx)
		if err != nil {
			return err
		}
		return s.boardInfo(info)
	case "add":
		return s.add(ctx, p)
	case "show":
		el, rev, err := p.Get(ctx, s.args[0])
		if err != nil {
			return err
		}
		var children []model.Element
		if el.Type == model.TypeEpic || el.Type == model.TypeStory {
			if list, _, lerr := p.List(ctx, model.ListFilter{ParentID: el.ID}); lerr == nil {
				children = list
			}
		}
		return s.showWithChildren(el, rev, children)
	case "list":
		return s.list(ctx, p)
	case "update":
		return s.update(ctx, p)
	case "status":
		return s.status(ctx, p)
	case "claim":
		by := f.value("by")
		if strings.TrimSpace(by) == "" {
			return invalid("--by is required for claim")
		}
		el, rev, err := p.Claim(ctx, s.args[0], model.ClaimInput{
			Assignee: by, Branch: f.value("branch"), Note: f.value("note"),
		}, s.expected)
		return s.elementAction(el, rev, err, f.value("branch") != "", false, f.value("note") != "")
	case "release":
		status := f.value("status")
		if f.valuePtr("status") != nil && status != model.StatusOpen && status != model.StatusBlocked {
			return invalid("release status must be open or blocked")
		}
		return s.element(p.Release(ctx, s.args[0], model.ReleaseInput{
			Assignee: f.value("by"), Status: status, Note: f.value("note"),
		}, s.expected))
	case "link", "unlink":
		blocker := f.value("blocked-by")
		if blocker == "" {
			return invalid("--blocked-by is required for %s", s.command)
		}
		if s.command == "link" {
			return s.element(p.Link(ctx, s.args[0], blocker, s.expected))
		}
		return s.element(p.Unlink(ctx, s.args[0], blocker, s.expected))
	case "note":
		if strings.TrimSpace(s.args[1]) == "" {
			return invalid("note text cannot be empty")
		}
		return s.elementNote(p.AddNote(ctx, s.args[0], s.author(), s.args[1], s.expected))
	case "check":
		return s.check(ctx, p)
	case "rm":
		return s.revision(p.Delete(ctx, s.args[0], s.expected))
	case "resource add":
		return s.attachFile(ctx, p)
	case "resource link":
		return s.attachLink(ctx, p)
	case "resource list":
		return s.resources(p.ListResources(ctx, s.args[0]))
	case "resource get":
		return s.getResource(ctx, p)
	case "resource rm":
		if err := model.ValidateResourceName(s.args[1]); err != nil {
			return err
		}
		return s.revision(p.RemoveResource(ctx, s.args[0], s.args[1], s.expected))
	case "frontier":
		if err := checkChoice(f.valuePtr("type"), "type", model.ValidType); err != nil {
			return err
		}
		return s.frontier(p.Frontier(ctx, model.FrontierOptions{
			IncludeAssigned: f.enabled("all"), Type: f.value("type"), Repo: f.value("repo"),
		}))
	case "plan":
		return s.plan(ctx, p)
	case "diagnose":
		report, err := p.Diagnose(ctx)
		if err != nil {
			return err
		}
		if err := s.diagnosis(report); err != nil {
			return err
		}
		if !report.Healthy {
			return model.NewError(model.ErrStorageError, "board diagnosis failed")
		}
		return nil
	case "export":
		return s.export(ctx, p)
	case "import":
		return s.importSnapshot(ctx, p)
	default:
		return invalid("unknown command %q", s.command)
	}
}

func (s *commandRun) add(ctx context.Context, p model.DataProvider) error {
	kind, title := s.args[0], s.args[1]
	if !model.ValidType(kind) {
		return invalid("invalid type %q", kind)
	}
	f := s.flags
	if err := checkChoice(f.valuePtr("priority"), "priority", model.ValidPriority); err != nil {
		return err
	}
	return s.element(p.Create(ctx, model.CreateInput{
		Type: kind, Title: title, ParentID: f.value("parent"),
		Description: f.value("desc"), AcceptanceCriteria: f.value("ac"),
		Priority: f.value("priority"), Repo: f.value("repo"),
		Labels: model.NormalizeLabels(f.csv("label")), BlockedBy: f.csv("blocked-by"),
		Checklist: f["check"],
	}, s.expected))
}

func (s *commandRun) list(ctx context.Context, p model.DataProvider) error {
	f := s.flags
	if err := checkChoice(f.valuePtr("type"), "type", model.ValidType); err != nil {
		return err
	}
	if err := checkChoice(f.valuePtr("status"), "status", model.ValidStatus); err != nil {
		return err
	}
	isBlocked, isUnblocked := f.enabled("blocked"), f.enabled("unblocked")
	if isBlocked && isUnblocked {
		return invalid("--blocked and --unblocked are mutually exclusive")
	}
	var blocked *bool
	if isBlocked || isUnblocked {
		blocked = &isBlocked
	}
	return s.elements(p.List(ctx, model.ListFilter{
		Type: f.value("type"), Status: f.value("status"), ParentID: f.value("parent"),
		Repo: f.value("repo"), Assignee: f.value("assignee"), Label: f.value("label"),
		Search: f.value("search"), Blocked: blocked,
	}))
}

func (s *commandRun) update(ctx context.Context, p model.DataProvider) error {
	f := s.flags
	status, priority := f.valuePtr("status"), f.valuePtr("priority")
	if err := checkChoice(status, "status", model.ValidStatus); err != nil {
		return err
	}
	if err := checkChoice(priority, "priority", model.ValidPriority); err != nil {
		return err
	}
	return s.element(p.Update(ctx, s.args[0], model.UpdatePatch{
		Title: f.valuePtr("title"), Description: f.valuePtr("desc"), AcceptanceCriteria: f.valuePtr("ac"),
		Status: status, Priority: priority, ParentID: f.valuePtr("parent"), Repo: f.valuePtr("repo"),
		Assignee: f.valuePtr("assignee"), Branch: f.valuePtr("branch"), CommitSHA: f.valuePtr("commit"),
		AddLabels:    model.NormalizeLabels(f.csv("add-label")),
		RemoveLabels: model.NormalizeLabels(f.csv("rm-label")),
	}, s.expected))
}

func (s *commandRun) status(ctx context.Context, p model.DataProvider) error {
	id, status := s.args[0], s.args[1]
	if !model.ValidStatus(status) {
		return invalid("invalid status %q", status)
	}
	note := s.flags.valuePtr("note")
	if note != nil && strings.TrimSpace(*note) == "" {
		return invalid("note text cannot be empty")
	}
	patch := model.UpdatePatch{
		Status: &status, CommitSHA: s.flags.valuePtr("commit"),
	}
	if note != nil {
		patch.Note = note
		patch.NoteAuthor = s.author()
	}
	el, rev, err := p.Update(ctx, id, patch, s.expected)
	return s.elementAction(el, rev, err, false, s.flags.valuePtr("commit") != nil, note != nil)
}

func (s *commandRun) author() string {
	if author := s.flags.valuePtr("author"); author != nil {
		return *author
	}
	if author := s.Env("SWARMA_BOARD_AUTHOR"); author != "" {
		return author
	}
	return s.Env("USER")
}

func (s *commandRun) check(ctx context.Context, p model.DataProvider) error {
	id, op, arg := s.args[0], s.args[1], s.args[2]
	action := model.ChecklistAction{Op: op}
	switch op {
	case "add":
		action.Text = arg
	case "done", "undo", "rm":
		index, err := strconv.Atoi(arg)
		if err != nil || index < 1 {
			return invalid("checklist index must be a positive integer")
		}
		action.Index = index
	default:
		return invalid("invalid checklist action %q", op)
	}
	return s.elementChecklist(p.ChecklistOp(ctx, id, action, s.expected))
}

func (s *commandRun) plan(ctx context.Context, p model.DataProvider) error {
	opts := model.PlanOptions{Active: s.flags.enabled("active")}
	if len(s.args) != 0 {
		opts.ScopeID = s.args[0]
	}
	var phase int
	if raw := s.flags.valuePtr("phase"); raw != nil {
		var err error
		phase, err = strconv.Atoi(*raw)
		if err != nil || phase < 1 {
			return invalid("--phase must be a positive integer")
		}
	}
	plan, revision, err := p.Plan(ctx, opts)
	if err != nil {
		return err
	}
	if phase > 0 {
		phases := make([]model.PlanPhase, 0, 1)
		for _, entry := range plan.Phases {
			if entry.Phase == phase {
				phases = append(phases, entry)
				break
			}
		}
		plan.Phases = phases
	} else if s.flags.enabled("critical-path") {
		plan.Phases = nil
	}
	if err := s.planResult(plan, revision); err != nil {
		return err
	}
	if !plan.Usable {
		return model.NewError(model.ErrUnusablePlan, "dependency plan is unusable")
	}
	return nil
}

func checkChoice(value *string, field string, valid func(string) bool) error {
	if value != nil && !valid(*value) {
		return invalid("invalid %s %q", field, *value)
	}
	return nil
}

func (s *commandRun) export(ctx context.Context, p model.DataProvider) error {
	snapshot, err := p.Export(ctx)
	if err != nil {
		return err
	}
	dest := s.args[0]
	if dest == "-" {
		return writeJSON(s.Out, snapshot)
	}
	if err := writeFile(s.localPath(dest), func(file *os.File) error {
		return writeJSON(file, snapshot)
	}); err != nil {
		return err
	}
	return s.exported(dest, snapshot.Revision)
}
