package team

import (
	"fmt"
	"sort"
	"strings"

	"github.com/zucchiniEvader/baggy/store"
)

// The task graph, after ../eta's tasks/graph.ts: which task waits for which,
// which is part of which, and what that means. Every rule is here; the
// runner, the tools and the UI ask a Graph rather than check for themselves.
//
//   - An edge (store.TaskDep) says a task does not start before another is
//     resolved: in review or done, or done only with RequireDone. Only the
//     start of the work waits (a first run, a rerun); a comment carrying a
//     task on does not.
//   - A task with subtasks does not run: its status is its subtasks'
//     (Derive), so waiting for a parent is waiting for all of them.
//   - A subtask waits for what its parents wait for, so a stage that waits
//     for another holds all its work back.
//   - An edge to a cancelled task never resolves: the task waiting on it
//     needs someone to remove the edge or cancel it.
//   - No cycles, counted the way the work really waits.

// Graph is the tasks and their edges as they stand.
type Graph struct {
	tasks    map[string]store.Task
	order    []string // by number
	out, in  map[string][]store.TaskDep
	children map[string][]store.Task
}

// NewGraph builds a graph; edges to tasks it was not given are left out.
func NewGraph(tasks []store.Task, deps []store.TaskDep) *Graph {
	g := &Graph{tasks: map[string]store.Task{}, out: map[string][]store.TaskDep{}, in: map[string][]store.TaskDep{}, children: map[string][]store.Task{}}
	sorted := append([]store.Task(nil), tasks...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Num < sorted[j].Num })
	for _, k := range sorted {
		g.tasks[k.ID] = k
		g.order = append(g.order, k.ID)
	}
	for _, k := range sorted {
		if _, ok := g.tasks[k.Parent]; ok && k.Parent != "" {
			g.children[k.Parent] = append(g.children[k.Parent], k)
		}
	}
	for _, d := range deps {
		if _, ok := g.tasks[d.TaskID]; !ok {
			continue
		}
		if _, ok := g.tasks[d.DependsOn]; !ok {
			continue
		}
		g.out[d.TaskID] = append(g.out[d.TaskID], d)
		g.in[d.DependsOn] = append(g.in[d.DependsOn], d)
	}
	return g
}

// LoadGraph is every task's graph from the store.
func LoadGraph(s *store.Store) (*Graph, error) {
	ks, err := s.Tasks(store.TaskFilter{})
	if err != nil {
		return nil, err
	}
	ds, err := s.TaskDeps()
	if err != nil {
		return nil, err
	}
	return NewGraph(ks, ds), nil
}

// TaskName is a task as a reader names it: #12 "Title".
func TaskName(k store.Task) string {
	if k.Num == 0 {
		return fmt.Sprintf("the new task %q", k.Title)
	}
	return fmt.Sprintf("#%d %q", k.Num, k.Title)
}

func (g *Graph) Task(id string) (store.Task, bool) { k, ok := g.tasks[id]; return k, ok }

// All are the graph's tasks, by number.
func (g *Graph) All() []store.Task {
	out := make([]store.Task, 0, len(g.order))
	for _, id := range g.order {
		out = append(out, g.tasks[id])
	}
	return out
}

// Children are a task's own subtasks, by number.
func (g *Graph) Children(id string) []store.Task { return g.children[id] }

// HasChildren reports whether a task is a parent, which does not run.
func (g *Graph) HasChildren(id string) bool { return len(g.children[id]) > 0 }

// Ancestors are its parent, the parent's parent and so on up.
func (g *Graph) Ancestors(id string) []store.Task {
	var out []store.Task
	seen := map[string]bool{id: true}
	for p := g.tasks[id].Parent; p != "" && !seen[p]; {
		k, ok := g.tasks[p]
		if !ok {
			break
		}
		out = append(out, k)
		seen[p] = true
		p = k.Parent
	}
	return out
}

// Descendants are every task under it, at any depth.
func (g *Graph) Descendants(id string) []store.Task {
	var out []store.Task
	seen := map[string]bool{id: true}
	var walk func(string)
	walk = func(at string) {
		for _, c := range g.children[at] {
			if !seen[c.ID] {
				seen[c.ID] = true
				out = append(out, c)
				walk(c.ID)
			}
		}
	}
	walk(id)
	return out
}

// Leaves are the tasks under it that do the work: those with no subtasks.
func (g *Graph) Leaves(id string) []store.Task {
	var out []store.Task
	for _, k := range g.Descendants(id) {
		if !g.HasChildren(k.ID) {
			out = append(out, k)
		}
	}
	return out
}

// Derive is the status a parent takes from its subtasks that are not
// cancelled, the first rule that holds; ok is false for a task with none.
// With every subtask cancelled it is blocked: the user decides.
func (g *Graph) Derive(id string) (string, bool) {
	cs := g.children[id]
	if len(cs) == 0 {
		return "", false
	}
	var live []string
	for _, c := range cs {
		if c.Status != store.TaskCancelled {
			live = append(live, c.Status)
		}
	}
	if len(live) == 0 {
		return store.TaskBlocked, true
	}
	all := func(f func(string) bool) bool {
		for _, s := range live {
			if !f(s) {
				return false
			}
		}
		return true
	}
	some := func(f func(string) bool) bool { return !all(func(s string) bool { return !f(s) }) }
	is := func(want ...string) func(string) bool {
		return func(s string) bool { return contains(want, s) }
	}
	switch {
	case all(is(store.TaskDone)):
		return store.TaskDone, true
	case all(is(store.TaskReview, store.TaskDone)):
		return store.TaskReview, true
	case some(is(store.TaskRunning)):
		return store.TaskRunning, true
	case some(is(store.TaskBlocked)):
		return store.TaskBlocked, true
	case some(is(store.TaskFailed)):
		return store.TaskFailed, true
	case some(is(store.TaskReview, store.TaskDone)):
		return store.TaskRunning, true // under way
	case some(is(store.TaskQueued)):
		return store.TaskQueued, true
	}
	return store.TaskBacklog, true
}

// Deps are the edges a task itself waits on; Dependents those that wait
// on it.
func (g *Graph) Deps(id string) []store.TaskDep       { return g.out[id] }
func (g *Graph) Dependents(id string) []store.TaskDep { return g.in[id] }

// Held is an edge a task waits on: its own, or a parent's (Inherited).
type Held struct {
	store.TaskDep
	Inherited bool
}

// HeldBy is what a task waits on: its own edges and its parents', each
// task waited for once, its own first.
func (g *Graph) HeldBy(id string) []Held {
	var out []Held
	seen := map[string]bool{}
	owners := []string{id}
	for _, a := range g.Ancestors(id) {
		owners = append(owners, a.ID)
	}
	for i, o := range owners {
		for _, d := range g.out[o] {
			if !seen[d.DependsOn] {
				seen[d.DependsOn] = true
				out = append(out, Held{d, i > 0})
			}
		}
	}
	return out
}

// Edge states.
const (
	DepResolved  = "resolved"
	DepWaiting   = "waiting"
	DepCancelled = "cancelled" // never resolves by itself
)

// State is where an edge stands. A parent's status is its subtasks', so it
// answers for them.
func (g *Graph) State(d store.TaskDep) string {
	switch k := g.tasks[d.DependsOn]; {
	case k.Status == store.TaskCancelled:
		return DepCancelled
	case k.Status == store.TaskDone, k.Status == store.TaskReview && !d.RequireDone:
		return DepResolved
	}
	return DepWaiting
}

// Gate is whether a task's work may start as far as what it waits for goes:
// nothing in Waiting or Cancelled. Cancelled is broken: the user decides.
type Gate struct {
	Waiting, Cancelled []store.Task
}

func (g Gate) Open() bool { return len(g.Waiting) == 0 && len(g.Cancelled) == 0 }

// Gate reads what a task and its parents wait for.
func (g *Graph) Gate(id string) Gate {
	var out Gate
	for _, h := range g.HeldBy(id) {
		switch g.State(h.TaskDep) {
		case DepWaiting:
			out.Waiting = append(out.Waiting, g.tasks[h.DependsOn])
		case DepCancelled:
			out.Cancelled = append(out.Cancelled, g.tasks[h.DependsOn])
		}
	}
	return out
}

// Why says why a gate holds, "" when it is open.
func (gt Gate) Why() string {
	names := func(ks []store.Task) string {
		var s []string
		for _, k := range ks {
			s = append(s, fmt.Sprintf("#%d", k.Num))
		}
		return strings.Join(s, ", ")
	}
	if len(gt.Cancelled) > 0 {
		return fmt.Sprintf("it waits for %s, which was cancelled: remove that dependency or cancel this task", names(gt.Cancelled))
	}
	if len(gt.Waiting) > 0 {
		return "waits for " + names(gt.Waiting) + " (to be in review or done)"
	}
	return ""
}

// with is the graph with one task added or changed.
func (g *Graph) with(k store.Task, extra ...store.TaskDep) *Graph {
	ks := make([]store.Task, 0, len(g.tasks)+1)
	for _, id := range g.order {
		if id != k.ID {
			ks = append(ks, g.tasks[id])
		}
	}
	ks = append(ks, k)
	var ds []store.TaskDep
	for _, id := range g.order {
		ds = append(ds, g.out[id]...)
	}
	return NewGraph(ks, append(ds, extra...))
}

// CheckDep refuses an edge that cannot be: to itself, to a task cancelled,
// or one that closes a cycle (said as #1 → #2 → #1). An edge that is there
// already is fine: changing its RequireDone is always allowed.
func (g *Graph) CheckDep(taskID, on string) error {
	k, ok := g.tasks[taskID]
	if !ok {
		return fmt.Errorf("no task %s", taskID)
	}
	target, ok := g.tasks[on]
	if !ok {
		return fmt.Errorf("no task %s", on)
	}
	if taskID == on {
		return fmt.Errorf("%s cannot wait for itself", TaskName(k))
	}
	for _, d := range g.out[taskID] {
		if d.DependsOn == on {
			return nil
		}
	}
	if target.Status == store.TaskCancelled {
		return fmt.Errorf("%s is cancelled, so %s cannot wait for it", TaskName(target), TaskName(k))
	}
	for _, a := range g.Ancestors(taskID) {
		if a.ID == on {
			return fmt.Errorf("%s cannot wait for %s: it is part of it, and waiting for a parent is waiting for all its subtasks, itself too", TaskName(k), TaskName(target))
		}
	}
	for _, d := range g.Descendants(taskID) {
		if d.ID == on {
			return fmt.Errorf("%s cannot wait for %s, its own subtask: a subtask waits for what its parents wait for, so it would wait for itself", TaskName(k), TaskName(target))
		}
	}
	after := g.with(k, store.TaskDep{TaskID: taskID, DependsOn: on})
	if c := after.cycle(taskID); c != "" {
		return fmt.Errorf("%s cannot wait for %s: that closes a cycle, %s (a subtask waits for what its parents wait for, and waiting for a parent is waiting for its subtasks)", TaskName(k), TaskName(target), c)
	}
	return nil
}

// CheckParent refuses a parent that cannot be: the task itself or one of
// its subtasks, or one that closes a cycle of waiting.
func (g *Graph) CheckParent(taskID, parentID string) error {
	k, ok := g.tasks[taskID]
	if !ok {
		return fmt.Errorf("no task %s", taskID)
	}
	p, ok := g.tasks[parentID]
	if !ok {
		return fmt.Errorf("no task %s", parentID)
	}
	if k.Parent == parentID {
		return nil
	}
	if taskID == parentID {
		return fmt.Errorf("%s cannot be its own parent", TaskName(k))
	}
	for _, d := range g.Descendants(taskID) {
		if d.ID == parentID {
			return fmt.Errorf("%s cannot be the parent of %s: it is a subtask of it", TaskName(p), TaskName(k))
		}
	}
	k.Parent = parentID
	if c := g.with(k).cycle(taskID); c != "" {
		return fmt.Errorf("%s cannot be a subtask of %s: that closes a cycle, %s (a subtask waits for what its parents wait for)", TaskName(k), TaskName(p), c)
	}
	return nil
}

// waitsFor is what a task really waits for: the tasks doing the work, the
// edge's task or the leaves under it.
func (g *Graph) waitsFor(id string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(x string) {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	for _, h := range g.HeldBy(id) {
		leaves := g.Leaves(h.DependsOn)
		if len(leaves) == 0 {
			add(h.DependsOn)
		}
		for _, l := range leaves {
			add(l.ID)
		}
	}
	return out
}

// cycle is a cycle of waiting as "#1 → #2 → #1", looked for from `from`
// first; "" when there is none.
func (g *Graph) cycle(from string) string {
	done := map[string]bool{}
	on := map[string]bool{}
	var path []string
	var walk func(string) []string
	walk = func(id string) []string {
		if on[id] {
			for i, p := range path {
				if p == id {
					return append(append([]string(nil), path[i:]...), id)
				}
			}
		}
		if done[id] {
			return nil
		}
		path = append(path, id)
		on[id] = true
		for _, next := range g.waitsFor(id) {
			if c := walk(next); c != nil {
				return c
			}
		}
		path = path[:len(path)-1]
		on[id] = false
		done[id] = true
		return nil
	}
	for _, id := range append([]string{from}, g.order...) {
		if c := walk(id); c != nil {
			var s []string
			for _, x := range c {
				s = append(s, fmt.Sprintf("#%d", g.tasks[x].Num))
			}
			return strings.Join(s, " → ")
		}
	}
	return ""
}

// Plan is a set of tasks laid out in steps, as a plan view shows them.
type Plan struct {
	Steps    [][]store.Task // in order; the tasks of one step can run side by side
	StepOf   map[string]int // each task's step, from 1
	Critical []string       // the longest chain of waiting, first to last
}

// PlanOf lays tasks out in steps: one with nothing to wait for among them is
// step 1, any other one step after the latest of what it waits for. Edges to
// tasks outside the set do not count. The critical path is the longest
// chain; of two as long, the one with the lower numbers.
func (g *Graph) PlanOf(ks []store.Task) Plan {
	here := map[string]bool{}
	for _, k := range ks {
		here[k.ID] = true
	}
	p := Plan{StepOf: map[string]int{}}
	prev := map[string]string{} // on the longest chain to it
	var step func(id string, seen map[string]bool) int
	step = func(id string, seen map[string]bool) int {
		if s, ok := p.StepOf[id]; ok {
			return s
		}
		if seen[id] { // a cycle the store should never hold
			return 1
		}
		seen[id] = true
		s := 1
		for _, d := range g.out[id] {
			if !here[d.DependsOn] {
				continue
			}
			if n := step(d.DependsOn, seen) + 1; n > s || n == s && g.tasks[d.DependsOn].Num < g.tasks[prev[id]].Num {
				s, prev[id] = n, d.DependsOn
			}
		}
		p.StepOf[id] = s
		return s
	}
	sorted := append([]store.Task(nil), ks...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Num < sorted[j].Num })
	end := ""
	for _, k := range sorted {
		s := step(k.ID, map[string]bool{})
		for len(p.Steps) < s {
			p.Steps = append(p.Steps, nil)
		}
		p.Steps[s-1] = append(p.Steps[s-1], k)
		if end == "" || s > p.StepOf[end] {
			end = k.ID
		}
	}
	if end != "" && p.StepOf[end] > 1 {
		for at := end; at != ""; at = prev[at] {
			p.Critical = append([]string{at}, p.Critical...)
		}
	}
	return p
}
