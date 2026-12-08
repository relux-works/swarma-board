package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"unicode"

	"github.com/relux-works/swarma-board/internal/model"
)

type output struct {
	writer io.Writer
	json   bool
}

func printError(out io.Writer, asJSON bool, err error) {
	boardErr, ok := model.AsError(err)
	if !ok {
		boardErr = model.NewError(model.ErrStorageError, err.Error())
	}
	if asJSON {
		_ = writeJSON(out, boardErr)
		return
	}
	fmt.Fprintf(out, "error [%s]: %s\n", cell(boardErr.Code), cell(boardErr.Message))
}

func writeJSON(out io.Writer, value any) error {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	return encoder.Encode(value)
}

func (o output) result(data any, text func(*tabwriter.Writer)) error {
	if o.json {
		return writeJSON(o.writer, data)
	}
	var buf strings.Builder
	tw := tabwriter.NewWriter(&buf, 0, 4, 2, ' ', 0)
	text(tw)
	tw.Flush()
	_, err := io.WriteString(o.writer, buf.String())
	return err
}

func cell(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
}

func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

func (o output) initialized(project, mode, target string) error {
	data := struct {
		Project string `json:"project"`
		Mode    string `json:"mode"`
		Target  string `json:"target"`
	}{project, mode, target}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "PROJECT\t%s\nMODE\t%s\nTARGET\t%s\n", cell(project), mode, cell(target))
	})
}

func (o output) boardInfo(info model.BoardInfo) error {
	return o.result(info, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "PROJECT\t%s\nMODE\t%s\nTARGET\t%s\nREVISION\t%d\nELEMENTS\t%d\n",
			cell(info.Project), cell(info.Mode), cell(info.Target), info.Revision, info.TotalElements)
		for _, kind := range slices.Sorted(maps.Keys(info.ByType)) {
			fmt.Fprintf(w, "TYPE\t%s\t%d\n", cell(kind), info.ByType[kind])
		}
		for _, status := range slices.Sorted(maps.Keys(info.ByStatus)) {
			fmt.Fprintf(w, "STATUS\t%s\t%d\n", cell(status), info.ByStatus[status])
		}
	})
}

const elementHeader = "ID\tTYPE\tSTATUS\tPRIORITY\tREPO\tASSIGNEE\tTITLE\tBLOCKED BY"

func elementRow(w *tabwriter.Writer, e model.Element) {
	fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s", cell(e.ID), cell(e.Type), cell(e.Status),
		cell(e.Priority), cell(e.Repo), cell(e.Assignee), cell(e.Title), cell(strings.Join(e.BlockedBy, ",")))
}

func elementTable(w *tabwriter.Writer, elements []model.Element) {
	fmt.Fprintln(w, elementHeader)
	for _, element := range elements {
		elementRow(w, element)
		fmt.Fprintln(w)
	}
}

func (o output) element(element model.Element, revision model.Revision, err error) error {
	return o.elementResult(element, revision, err, false, false, false, false, false, nil)
}

func (o output) elementNote(element model.Element, revision model.Revision, err error) error {
	return o.elementResult(element, revision, err, false, false, false, true, false, nil)
}

func (o output) elementChecklist(element model.Element, revision model.Revision, err error) error {
	return o.elementResult(element, revision, err, false, false, false, false, true, nil)
}

func (o output) elementAction(element model.Element, revision model.Revision, err error, showBranch, showCommit, showNote bool) error {
	return o.elementResult(element, revision, err, false, showBranch, showCommit, showNote, false, nil)
}

func (o output) showWithChildren(element model.Element, revision model.Revision, children []model.Element) error {
	return o.elementResult(element, revision, nil, true, false, false, false, false, children)
}

func (o output) elementResult(element model.Element, revision model.Revision, err error, details, showBranch, showCommit, showLastNote, showChecklist bool, children []model.Element) error {
	if err != nil {
		return err
	}
	data := struct {
		model.Element
		Revision model.Revision  `json:"revision"`
		Children []model.Element `json:"children,omitempty"`
	}{element, revision, children}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\n\n", revision)
		elementTable(w, []model.Element{element})
		if details {
			elementDetails(w, element, children)
			return
		}
		metaPrinted := false
		if showBranch && element.Branch != "" {
			if !metaPrinted {
				fmt.Fprintln(w)
				metaPrinted = true
			}
			fmt.Fprintf(w, "BRANCH\t%s\n", cell(element.Branch))
		}
		if showCommit && element.CommitSHA != "" {
			if !metaPrinted {
				fmt.Fprintln(w)
				metaPrinted = true
			}
			fmt.Fprintf(w, "COMMIT\t%s\n", cell(element.CommitSHA))
		}
		if showChecklist && len(element.Checklist) > 0 {
			if !metaPrinted {
				fmt.Fprintln(w)
				metaPrinted = true
			}
			for i, item := range element.Checklist {
				mark := " "
				if item.Done {
					mark = "x"
				}
				fmt.Fprintf(w, "CHECK\t%d\t[%s] %s\n", i+1, mark, cell(item.Text))
			}
		}
		if showLastNote && len(element.Notes) > 0 {
			if !metaPrinted {
				fmt.Fprintln(w)
			}
			last := element.Notes[len(element.Notes)-1]
			fmt.Fprintf(w, "NOTE\t%s\t%s\n", cell(last.Author), cell(last.Text))
		}
	})
}

func elementDetails(w *tabwriter.Writer, e model.Element, children []model.Element) {
	fmt.Fprintln(w)
	fields := [][2]string{
		{"PARENT", e.ParentID}, {"BRANCH", e.Branch}, {"COMMIT", e.CommitSHA},
		{"LABELS", strings.Join(e.Labels, ",")}, {"DESCRIPTION", e.Description},
		{"ACCEPTANCE", e.AcceptanceCriteria},
	}
	for _, field := range fields {
		if field[1] != "" {
			fmt.Fprintf(w, "%s\t%s\n", field[0], cell(field[1]))
		}
	}
	for i, item := range e.Checklist {
		mark := " "
		if item.Done {
			mark = "x"
		}
		fmt.Fprintf(w, "CHECK\t%d\t[%s] %s\n", i+1, mark, cell(item.Text))
	}
	for _, note := range e.Notes {
		fmt.Fprintf(w, "NOTE\t%s\t%s\n", cell(note.Author), cell(note.Text))
	}
	if len(children) > 0 {
		doneCount := 0
		for _, c := range children {
			if c.Status == model.StatusDone {
				doneCount++
			}
		}
		fmt.Fprintf(w, "\nCHILDREN\t%d/%d done\n", doneCount, len(children))
		elementTable(w, children)
	}
	if len(e.Resources) > 0 {
		fmt.Fprintln(w)
		resourceTable(w, e.Resources)
	}
}

func (o output) elements(items []model.Element, revision model.Revision, err error) error {
	if err != nil {
		return err
	}
	data := struct {
		Elements []model.Element `json:"elements"`
		Revision model.Revision  `json:"revision"`
	}{nonNil(items), revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\n\n", revision)
		elementTable(w, items)
	})
}

func (o output) revision(revision model.Revision, err error) error {
	if err != nil {
		return err
	}
	data := struct {
		Revision model.Revision `json:"revision"`
	}{revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\n", revision)
	})
}

func resourceTable(w *tabwriter.Writer, items []model.Resource) {
	fmt.Fprintln(w, "NAME\tKIND\tBYTES\tURI\tSHA256\tDESCRIPTION")
	for _, res := range items {
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\n", cell(res.Name), cell(res.Kind), res.Size,
			cell(res.URI), cell(res.SHA256), cell(res.Description))
	}
}

func (o output) resource(res model.Resource, revision model.Revision, err error) error {
	if err != nil {
		return err
	}
	data := struct {
		model.Resource
		Revision model.Revision `json:"revision"`
	}{res, revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\n\n", revision)
		resourceTable(w, []model.Resource{res})
	})
}

func (o output) resources(items []model.Resource, revision model.Revision, err error) error {
	if err != nil {
		return err
	}
	data := struct {
		Resources []model.Resource `json:"resources"`
		Revision  model.Revision   `json:"revision"`
	}{nonNil(items), revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\n\n", revision)
		resourceTable(w, items)
	})
}

func (o output) downloaded(file string, res model.Resource) error {
	data := struct {
		File string `json:"file"`
		model.Resource
	}{file, res}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "FILE\t%s\nBYTES\t%d\n", cell(file), res.Size)
	})
}

func (o output) exported(file string, revision model.Revision) error {
	data := struct {
		File     string         `json:"file"`
		Revision model.Revision `json:"revision"`
	}{file, revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "FILE\t%s\nREVISION\t%d\n", cell(file), revision)
	})
}

func (o output) frontier(items []model.FrontierItem, revision model.Revision, err error) error {
	if err != nil {
		return err
	}
	data := struct {
		Items    []model.FrontierItem `json:"items"`
		Revision model.Revision       `json:"revision"`
	}{nonNil(items), revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\n\n", revision)
		fmt.Fprintln(w, "ID\tTYPE\tSTATUS\tPRIORITY\tREPO\tASSIGNEE\tTITLE\tCRITICAL\tUNLOCKS")
		for _, item := range items {
			e := item.Element
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%t\t%d\n",
				cell(e.ID), cell(e.Type), cell(e.Status), cell(e.Priority),
				cell(e.Repo), cell(e.Assignee), cell(e.Title), item.OnCriticalPath, item.BlocksCount)
		}
	})
}

func (o output) planResult(plan model.Plan, revision model.Revision) error {
	plan.Phases = nonNil(plan.Phases)
	plan.CriticalPath = nonNil(plan.CriticalPath)
	plan.Cycles = nonNil(plan.Cycles)
	plan.Problems = nonNil(plan.Problems)
	data := struct {
		model.Plan
		Revision model.Revision `json:"revision"`
	}{plan, revision}
	return o.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "REVISION\t%d\nUSABLE\t%t\nELEMENTS\t%d\nPHASES\t%d\n",
			revision, plan.Usable, plan.TotalElements, plan.TotalPhases)
		if plan.ScopeID != "" {
			fmt.Fprintf(w, "SCOPE\t%s\n", cell(plan.ScopeID))
		}
		if len(plan.CriticalPath) > 0 {
			fmt.Fprintf(w, "CRITICAL PATH\t%s\n", cell(strings.Join(plan.CriticalPath, " -> ")))
		}
		for _, phase := range plan.Phases {
			fmt.Fprintf(w, "\nPHASE %d\n", phase.Phase)
			elementTable(w, phase.Elements)
		}
		problems(w, plan.Cycles, plan.Problems, nil)
	})
}

func (o output) diagnosis(report model.DiagnoseReport) error {
	report.Cycles = nonNil(report.Cycles)
	report.Problems = nonNil(report.Problems)
	report.Warnings = nonNil(report.Warnings)
	return o.result(report, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "HEALTHY\t%t\nREVISION\t%d\n", report.Healthy, report.Revision)
		problems(w, report.Cycles, report.Problems, report.Warnings)
	})
}

func problems(w *tabwriter.Writer, cycles []model.Cycle, problems, warnings []model.Problem) {
	for _, cycle := range cycles {
		chain := cycle.Chain
		if len(chain) == 0 {
			chain = cycle.Members
		}
		fmt.Fprintf(w, "CYCLE\t%s\n", cell(strings.Join(chain, " -> ")))
	}
	for _, problem := range problems {
		fmt.Fprintf(w, "PROBLEM\t%s\t%s\t%s\n", cell(problem.ElementID), cell(problem.TargetID), cell(problem.Reason))
	}
	for _, warning := range warnings {
		fmt.Fprintf(w, "WARNING\t%s\t%s\t%s\n", cell(warning.ElementID), cell(warning.TargetID), cell(warning.Reason))
	}
}

func (s *commandRun) clientVersion() error {
	commit := s.Commit
	if commit == "" {
		commit = "dev"
	}
	data := struct {
		Product       string `json:"product"`
		Commit        string `json:"commit"`
		SchemaVersion int    `json:"schema_version"`
	}{"swarma-board", commit, model.SchemaVersion}
	return s.result(data, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "%s\t%s\nschema\t%d\n", data.Product, cell(commit), data.SchemaVersion)
	})
}

func (o output) serverVersion(version model.ServerVersion) error {
	return o.result(version, func(w *tabwriter.Writer) {
		fmt.Fprintf(w, "%s\t%s\napi\t%s\n", cell(version.Product), cell(version.Commit), cell(version.APIVersion))
	})
}
