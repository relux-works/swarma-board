package domain

import (
	"context"
	"slices"
	"sort"

	"github.com/relux-works/swarma-board/internal/model"
)

type graph struct {
	ids                            []string
	nodes                          map[string]*model.Element
	blockers, dependents, children map[string][]string
}

func newGraph(s *model.BoardState) *graph {
	g := &graph{nodes: map[string]*model.Element{}, blockers: map[string][]string{}, dependents: map[string][]string{}, children: map[string][]string{}}
	for i := range s.Elements {
		el := &s.Elements[i]
		id := key(el.ID)
		g.ids = append(g.ids, id)
		g.nodes[id] = el
		if el.ParentID != "" {
			p := key(el.ParentID)
			g.children[p] = append(g.children[p], id)
		}
		for _, b := range el.BlockedBy {
			g.blockers[id] = append(g.blockers[id], key(b))
		}
		g.blockers[id] = model.UniqueSorted(g.blockers[id])
	}
	slices.Sort(g.ids)
	for _, id := range g.ids {
		for _, b := range g.blockers[id] {
			g.dependents[b] = append(g.dependents[b], id)
		}
	}
	return g
}

func (g *graph) blocked(el *model.Element) bool {
	for _, id := range g.blockers[key(el.ID)] {
		if b := g.nodes[id]; b == nil || b.Status != model.StatusDone {
			return true
		}
	}
	return false
}

func (g *graph) validParent(el *model.Element) bool {
	if el.ParentID == "" {
		return true
	}
	p := g.nodes[key(el.ParentID)]
	return p != nil && model.AllowedParent(el.Type, p.Type)
}

// Call after checking parent types. The allowed type hierarchy bounds the walk.
func (g *graph) ancestor(id, ancestor string) bool {
	for p := g.nodes[id].ParentID; p != ""; p = g.nodes[key(p)].ParentID {
		if key(p) == ancestor {
			return true
		}
	}
	return false
}

func (g *graph) checkAncestry(id, blocker string) error {
	if g.ancestor(id, blocker) || g.ancestor(blocker, id) {
		return model.NewError(model.ErrDependencyConflict, "dependency within hierarchy: "+id+" and "+blocker)
	}
	return nil
}

func (g *graph) validate() error {
	for _, id := range g.ids {
		if !g.validParent(g.nodes[id]) {
			return model.NewError(model.ErrInvalidParent, "invalid parent for "+id)
		}
	}
	for _, id := range g.ids {
		for _, b := range g.blockers[id] {
			if g.nodes[b] == nil {
				return missing(b)
			}
			if err := g.checkAncestry(id, b); err != nil {
				return err
			}
		}
	}
	if cycles := g.cycles(); len(cycles) > 0 {
		return model.ErrorWithDetails(model.ErrDependencyCycle, "dependency cycle", map[string]any{"cycles": cycles})
	}
	return nil
}

// Tarjan's low-link search reports every cyclic strongly connected component,
// including single-element components with a self-edge.
func (g *graph) cycles() []model.Cycle {
	var cycles []model.Cycle
	index, low := map[string]int{}, map[string]int{}
	onStack := map[string]bool{}
	var stack []string
	next := 0
	var visit func(string)
	visit = func(id string) {
		next++
		index[id] = next
		low[id] = next
		stack = append(stack, id)
		onStack[id] = true
		for _, b := range g.blockers[id] {
			if g.nodes[b] == nil {
				continue
			}
			if index[b] == 0 {
				visit(b)
				low[id] = min(low[id], low[b])
			} else if onStack[b] {
				low[id] = min(low[id], index[b])
			}
		}
		if low[id] != index[id] {
			return
		}
		var members []string
		for {
			n := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[n] = false
			members = append(members, n)
			if n == id {
				break
			}
		}
		if len(members) > 1 || slices.Contains(g.blockers[id], id) {
			cycles = append(cycles, g.describeCycle(members))
		}
	}
	for _, id := range g.ids {
		if index[id] == 0 {
			visit(id)
		}
	}
	sort.Slice(cycles, func(i, j int) bool { return cycles[i].Members[0] < cycles[j].Members[0] })
	return cycles
}

func (g *graph) describeCycle(members []string) model.Cycle {
	slices.Sort(members)
	inside := map[string]bool{}
	for _, id := range members {
		inside[id] = true
	}
	c := model.Cycle{Members: members}
	for _, id := range members {
		for _, b := range g.blockers[id] {
			if inside[b] {
				c.Edges = append(c.Edges, model.Edge{BlockedID: id, BlockerID: b})
			}
		}
	}
	start := members[0]
	visited := map[string]bool{}
	var chain func(string) bool
	chain = func(id string) bool {
		visited[id] = true
		c.Chain = append(c.Chain, id)
		for _, b := range g.blockers[id] {
			if b == start {
				c.Chain = append(c.Chain, start)
				return true
			}
			if inside[b] && !visited[b] && chain(b) {
				return true
			}
		}
		c.Chain = c.Chain[:len(c.Chain)-1]
		return false
	}
	chain(start)
	return c
}

func (g *graph) scope(id string) (map[string]bool, error) {
	scope := map[string]bool{}
	if id == "" {
		for _, n := range g.ids {
			scope[n] = true
		}
		return scope, nil
	}
	el := g.nodes[id]
	if el == nil {
		return nil, missing(id)
	}
	hierarchy := el.Type == model.TypeEpic || el.Type == model.TypeStory
	pending := []string{id}
	scope[id] = true
	for len(pending) > 0 {
		n := pending[0]
		pending = pending[1:]
		add := func(ids []string) {
			for _, v := range ids {
				if !scope[v] && g.nodes[v] != nil {
					scope[v] = true
					pending = append(pending, v)
				}
			}
		}
		if hierarchy {
			add(g.children[n])
		} else {
			add(g.blockers[n])
			add(g.dependents[n])
		}
	}
	return scope, nil
}

func (g *graph) problems(scope map[string]bool) []model.Problem {
	var out []model.Problem
	for _, id := range g.ids {
		if scope != nil && !scope[id] {
			continue
		}
		for _, b := range g.blockers[id] {
			el := g.nodes[b]
			add := func(reason string) { out = append(out, model.Problem{ElementID: id, TargetID: b, Reason: reason}) }
			if el == nil {
				add("dangling")
				continue
			}
			if scope != nil && !scope[b] {
				add("out_of_scope")
			}
			if el.Status == model.StatusCancelled {
				add("cancelled_blocker")
			}
			if g.nodes[id].Status == model.StatusDone && !model.IsTerminal(el.Status) {
				add("done_with_active_blocker")
			}
		}
	}
	return out
}

func (g *graph) plan(opts model.PlanOptions) (model.Plan, error) {
	scope, err := g.scope(key(opts.ScopeID))
	if err != nil {
		return model.Plan{}, err
	}
	p := model.Plan{ScopeID: key(opts.ScopeID), Active: opts.Active, Cycles: g.cycles(), Problems: g.problems(scope)}
	p.Usable = len(p.Cycles) == 0 && len(p.Problems) == 0
	degree := map[string]int{}
	for _, id := range g.ids {
		el := g.nodes[id]
		if !scope[id] || (opts.Active && el.Status == model.StatusDone) {
			continue
		}
		if (el.Type == model.TypeEpic || el.Type == model.TypeStory) && len(g.children[id]) > 0 {
			continue
		}
		degree[id] = 0
	}
	var wave []string
	for _, id := range g.ids {
		if _, ok := degree[id]; !ok {
			continue
		}
		for _, b := range g.blockers[id] {
			if _, ok := degree[b]; ok {
				degree[id]++
			}
		}
		if degree[id] == 0 {
			wave = append(wave, id)
		}
	}
	p.TotalElements = len(degree)
	var order []string
	for len(wave) > 0 {
		slices.Sort(wave)
		phase := model.PlanPhase{Phase: len(p.Phases) + 1}
		var next []string
		for _, id := range wave {
			item := *g.nodes[id]
			if opts.Active && len(item.BlockedBy) > 0 {
				var activeBlockers []string
				for _, b := range item.BlockedBy {
					if target := g.nodes[key(b)]; target == nil || target.Status != model.StatusDone {
						activeBlockers = append(activeBlockers, b)
					}
				}
				item.BlockedBy = activeBlockers
			}
			phase.Elements = append(phase.Elements, item)
			order = append(order, id)
			for _, d := range g.dependents[id] {
				if _, ok := degree[d]; ok {
					degree[d]--
					if degree[d] == 0 {
						next = append(next, d)
					}
				}
			}
		}
		p.Phases = append(p.Phases, phase)
		wave = next
	}
	p.TotalPhases = len(p.Phases)
	// Longest suffixes in reverse topological order allow a lexicographic
	// tie-break on the entire path without copying intermediate paths.
	length := map[string]int{}
	successor := map[string]string{}
	start := ""
	for i := len(order) - 1; i >= 0; i-- {
		id := order[i]
		length[id] = 1
		for _, d := range g.dependents[id] {
			if length[d] > 0 && length[d]+1 > length[id] {
				length[id] = length[d] + 1
				successor[id] = d
			}
		}
		if length[id] > length[start] || length[id] == length[start] && id < start {
			start = id
		}
	}
	for n := start; n != ""; n = successor[n] {
		p.CriticalPath = append(p.CriticalPath, n)
	}
	return p, nil
}

func (e *Engine) Plan(ctx context.Context, opts model.PlanOptions) (model.Plan, model.Revision, error) {
	s, err := e.backend.Load(ctx)
	if err != nil {
		return model.Plan{}, 0, err
	}
	p, err := newGraph(&s).plan(opts)
	return p, s.Revision, err
}

func (e *Engine) Frontier(ctx context.Context, opts model.FrontierOptions) ([]model.FrontierItem, model.Revision, error) {
	s, err := e.backend.Load(ctx)
	if err != nil {
		return nil, 0, err
	}
	g := newGraph(&s)
	p, err := g.plan(model.PlanOptions{Active: true})
	if err != nil {
		return nil, s.Revision, err
	}
	critical := map[string]bool{}
	for _, id := range p.CriticalPath {
		critical[id] = true
	}
	items := []model.FrontierItem{}
	for _, id := range g.ids {
		el := g.nodes[id]
		if model.IsTerminal(el.Status) || g.blocked(el) || !opts.IncludeAssigned && el.Assignee != "" ||
			opts.Type != "" && el.Type != opts.Type || opts.Repo != "" && el.Repo != opts.Repo {
			continue
		}
		if el.Type != model.TypeTask && el.Type != model.TypeBug && !(el.Type == model.TypeStory && len(g.children[id]) == 0) {
			continue
		}
		item := model.FrontierItem{Element: *el, OnCriticalPath: critical[id]}
		for _, d := range g.dependents[id] {
			if !model.IsTerminal(g.nodes[d].Status) {
				item.BlocksCount++
			}
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if x, y := model.PriorityRank(a.Element.Priority), model.PriorityRank(b.Element.Priority); x != y {
			return x < y
		}
		if a.OnCriticalPath != b.OnCriticalPath {
			return a.OnCriticalPath
		}
		return a.Element.ID < b.Element.ID
	})
	return items, s.Revision, nil
}

func (e *Engine) Diagnose(ctx context.Context) (model.DiagnoseReport, error) {
	var report model.DiagnoseReport
	err := e.view(ctx, func(s *model.BoardState, b BlobStore) error {
		g := newGraph(s)
		report = model.DiagnoseReport{Revision: s.Revision, Cycles: g.cycles(), Problems: g.problems(nil)}
		for _, id := range g.ids {
			el := g.nodes[id]
			if !g.validParent(el) {
				report.Problems = append(report.Problems, model.Problem{ElementID: id, TargetID: el.ParentID, Reason: "invalid_parent"})
			}
			if el.Status == model.StatusInProgress && el.Assignee == "" {
				report.Warnings = append(report.Warnings, model.Problem{ElementID: id, Reason: "in_progress_without_assignee"})
			}
			for _, r := range el.Resources {
				if r.Kind != model.ResourceKindFile {
					continue
				}
				has, err := b.HasBlob(ctx, id, r.Name)
				if err != nil {
					return err
				}
				if !has {
					report.Problems = append(report.Problems, model.Problem{ElementID: id, TargetID: r.Name, Reason: "missing_blob"})
				}
			}
		}
		report.Healthy = len(report.Problems) == 0 && len(report.Cycles) == 0
		return nil
	})
	return report, err
}
