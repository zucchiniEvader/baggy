package team

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/tool"
)

func TestGraphRules(t *testing.T) {
	k := func(id string, num int64, status, parent string) store.Task {
		return store.Task{ID: id, Num: num, Title: id, Status: status, Parent: parent}
	}
	dep := func(a, b string, done bool) store.TaskDep {
		return store.TaskDep{TaskID: a, DependsOn: b, RequireDone: done}
	}
	// stage s1 (a, b in parallel), stage s2 waits for s1; c under s2.
	g := NewGraph([]store.Task{
		k("s1", 1, store.TaskRunning, ""), k("a", 2, store.TaskReview, "s1"), k("b", 3, store.TaskRunning, "s1"),
		k("s2", 4, store.TaskQueued, ""), k("c", 5, store.TaskQueued, "s2"), k("x", 6, store.TaskReview, ""),
	}, []store.TaskDep{dep("s2", "s1", false), dep("b", "x", true)})
	if st, _ := g.Derive("s1"); st != store.TaskRunning {
		t.Errorf("s1 derives %s", st)
	}
	if gt := g.Gate("c"); len(gt.Waiting) != 1 || gt.Waiting[0].ID != "s1" {
		t.Errorf("c inherits s2's wait for s1: %+v", gt)
	}
	if gt := g.Gate("b"); len(gt.Waiting) != 1 { // x is in review, but b requires done
		t.Errorf("b's gate %+v", gt)
	}
	if !g.Gate("a").Open() {
		t.Error("a waits for nothing")
	}
	for _, c := range [][2]string{{"a", "s1"}, {"s1", "a"}, {"a", "c"}, {"x", "b"}} {
		if err := g.CheckDep(c[0], c[1]); err == nil {
			t.Errorf("%s waiting for %s should be refused", c[0], c[1])
		}
	}
	if err := g.CheckDep("c", "x"); err != nil {
		t.Error(err)
	}
	if err := g.CheckDep("a", "c"); err == nil || !strings.Contains(err.Error(), "→") {
		t.Errorf("a cycle is named: %v", err)
	}
	if err := g.CheckParent("s1", "c"); err == nil {
		t.Error("s1 under c closes a cycle")
	}
	// the plan of three tasks: p, q at step 1, r after both.
	pg := NewGraph([]store.Task{k("p", 1, store.TaskBacklog, ""), k("q", 2, store.TaskBacklog, ""), k("r", 3, store.TaskBacklog, "")},
		[]store.TaskDep{dep("r", "p", false), dep("r", "q", false)})
	plan := pg.PlanOf([]store.Task{pg.tasks["p"], pg.tasks["q"], pg.tasks["r"]})
	if len(plan.Steps) != 2 || len(plan.Steps[0]) != 2 || plan.StepOf["r"] != 2 || strings.Join(plan.Critical, ",") != "p,r" {
		t.Errorf("plan %+v", plan)
	}
	all := NewGraph([]store.Task{k("s", 1, store.TaskBacklog, ""), k("d", 2, store.TaskCancelled, "s")}, nil)
	if st, _ := all.Derive("s"); st != store.TaskBlocked {
		t.Errorf("every subtask cancelled: %s", st)
	}
}

// A stage of two subtasks, then a third task that waits for the stage: the
// two run side by side, the third only once both are ready, and the stage
// reports once, with both reports.
func TestTaskTreeRunsInOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	release := make(chan struct{})
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		if isWorker(system) {
			if msgs[len(msgs)-1].Role == agent.RoleTool {
				return say("")
			}
			title := strings.SplitN(strings.TrimPrefix(textOf(msgs[0]), "Task #"), "\n", 2)[0]
			mu.Lock()
			order = append(order, title)
			mu.Unlock()
			if strings.Contains(title, "Ship") {
				if !strings.Contains(textOf(msgs[0]), "It builds on this work") || !strings.Contains(textOf(msgs[0]), "did Left") {
					return finish("blocked", "no context: "+textOf(msgs[0]))
				}
			} else {
				<-release
			}
			return finish("done", "did "+strings.Fields(title)[1])
		}
		return say("noted: " + strings.SplitN(last(msgs), "\n", 2)[0])
	}))
	f.team.StartTasks()
	a := f.bot(t, "A")
	no := false
	stage, err := f.team.CreateTask(TaskSpec{Title: "Stage", Brief: "the stage", CreatedBy: a.ID, Start: false})
	if err != nil {
		t.Fatal(err)
	}
	var subs []store.Task
	for _, n := range []string{"Left", "Right"} {
		s, err := f.team.CreateTask(TaskSpec{Title: n, Brief: "do " + n, CreatedBy: a.ID, Parent: "#1", Start: true})
		if err != nil {
			t.Fatal(err)
		}
		subs = append(subs, s)
	}
	_ = no
	ship, err := f.team.CreateTask(TaskSpec{Title: "Ship", Brief: "ship it", CreatedBy: a.ID, DependsOn: []DepSpec{{Task: stage.ID}}, Start: true})
	if err != nil {
		t.Fatal(err)
	}
	get := func(id string) store.Task { k, _ := f.st.Task(id); return k }
	waitFor(t, "both subtasks at work", func() bool {
		return get(subs[0].ID).Status == store.TaskRunning && get(subs[1].ID).Status == store.TaskRunning
	})
	if st := get(stage.ID).Status; st != store.TaskRunning {
		t.Fatalf("the stage is %s", st)
	}
	if w := f.team.TaskWaiting(ship.ID); !strings.Contains(w, "#1") {
		t.Fatalf("Ship waits: %q", w)
	}
	if _, err := f.team.CreateTask(TaskSpec{Title: "Late", Brief: "x", CreatedBy: a.ID, Parent: subs[0].ID}); err == nil {
		t.Fatal("a task at work cannot take subtasks")
	}
	close(release)
	waitFor(t, "Ship ready", func() bool { return get(ship.ID).Status == store.TaskReview })
	f.team.Wait()
	mu.Lock()
	if len(order) != 3 || !strings.Contains(order[2], "Ship") {
		t.Fatalf("order %q", order)
	}
	mu.Unlock()
	dm, _ := f.st.DMOf(a.ID)
	var stageReports, subReports int
	for _, s := range f.texts(t, dm.ID) {
		if strings.Contains(s, `"Stage"`) && strings.Contains(s, "every subtask is ready") && strings.Contains(s, "did Left") && strings.Contains(s, "did Right") {
			stageReports++
		}
		if strings.Contains(s, `"Left" (`) && strings.Contains(s, "ready for review") {
			subReports++
		}
	}
	if stageReports != 1 || subReports != 0 {
		t.Fatalf("stage reports %d, subtask reports %d: %q", stageReports, subReports, f.texts(t, dm.ID))
	}
	// Accepting the stage accepts its subtasks.
	if _, err := f.team.SetTaskStatus(stage.ID, store.TaskDone, store.User); err != nil {
		t.Fatal(err)
	}
	if get(subs[0].ID).Status != store.TaskDone || get(subs[1].ID).Status != store.TaskDone || get(stage.ID).Status != store.TaskDone {
		t.Fatalf("after accepting: %s %s %s", get(subs[0].ID).Status, get(subs[1].ID).Status, get(stage.ID).Status)
	}
	if _, err := f.team.CreateTask(TaskSpec{Title: "Loop", Brief: "x", CreatedBy: a.ID, Parent: stage.ID, DependsOn: []DepSpec{{Task: ship.ID}}}); err == nil {
		t.Fatal("a subtask of what Ship waits for cannot wait for Ship")
	}
}

func TestCancelledDependencyHoldsAndWorktreeBuildsOnBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			return say("")
		}
		if isWorker(system) {
			return finish("done", "ok")
		}
		return say("noted")
	}))
	f.team.StartTasks()
	a := f.bot(t, "A")
	base, _ := f.team.CreateTask(TaskSpec{Title: "Base", Brief: "x", CreatedBy: a.ID, Folder: repo, Worktree: true, Start: true})
	get := func(id string) store.Task { k, _ := f.st.Task(id); return k }
	waitFor(t, "Base ready", func() bool { return get(base.ID).Status == store.TaskReview })
	next, err := f.team.CreateTask(TaskSpec{Title: "Next", Brief: "x", CreatedBy: a.ID, Folder: repo, Worktree: true, Start: true, DependsOn: []DepSpec{{Task: "#1"}}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Next ready", func() bool { return get(next.ID).Status == store.TaskReview })
	evs, _ := f.st.TaskEvents(next.ID, 0)
	found := false
	for _, e := range evs {
		found = found || strings.Contains(e.Text, "starts from baggy/task-1")
	}
	if !found {
		t.Fatalf("Next's worktree should start from Base's branch: %+v", evs)
	}

	// Waiting on a task that gets cancelled: it never starts by itself.
	gone, _ := f.team.CreateTask(TaskSpec{Title: "Gone", Brief: "x", CreatedBy: a.ID})
	held, err := f.team.CreateTask(TaskSpec{Title: "Held", Brief: "x", CreatedBy: a.ID, Start: true, DependsOn: []DepSpec{{Task: gone.ID}}})
	if err != nil {
		t.Fatal(err)
	}
	f.team.SetTaskStatus(gone.ID, store.TaskCancelled, store.User)
	if w := f.team.TaskWaiting(held.ID); !strings.Contains(w, "cancelled") {
		t.Fatalf("Held waits: %q", w)
	}
	if err := f.team.RemoveTaskDep(held.ID, gone.ID, store.User); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "Held ready", func() bool { return get(held.ID).Status == store.TaskReview })
	f.team.Wait()
}

// The tool builds a tree and shows it: list nests subtasks under their
// stage, get lays them out step by step.
func TestTasksToolBuildsATree(t *testing.T) {
	var mu sync.Mutex
	var results []string
	stepNo := 0
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		if isWorker(system) {
			return say("")
		}
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			mu.Lock()
			results = append(results, last(msgs))
			mu.Unlock()
		}
		mu.Lock()
		defer mu.Unlock()
		stepNo++
		switch stepNo {
		case 1:
			return call("tasks", map[string]any{"action": "create", "title": "Stage", "brief": "s", "start": false})
		case 2:
			return call("tasks", map[string]any{"action": "create", "title": "One", "brief": "1", "parent": "#1", "start": false})
		case 3:
			return call("tasks", map[string]any{"action": "create", "title": "Two", "brief": "2", "parent": "#1", "start": false})
		case 4:
			return call("tasks", map[string]any{"action": "create", "title": "Three", "brief": "3", "parent": "#1", "start": false,
				"depends_on": []map[string]any{{"task": "#2"}, {"task": "#3"}}})
		case 5:
			return call("tasks", map[string]any{"action": "edit", "task": "#2", "depends_on": []map[string]any{{"task": "#4"}}})
		case 6:
			return call("tasks", map[string]any{"action": "list"})
		case 7:
			return call("tasks", map[string]any{"action": "get", "task": "#1"})
		}
		return say("done")
	}))
	a := f.bot(t, "A")
	dm, _ := f.st.DMOf(a.ID)
	f.team.Send(dm.ID, "plan it", nil, nil)
	f.team.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(results) != 7 {
		t.Fatalf("results %q", results)
	}
	if !strings.Contains(results[1], "a subtask of #1") || !strings.Contains(results[4], "cycle") {
		t.Fatalf("create %q, the cycle %q", results[1], results[4])
	}
	if l := results[5]; !strings.Contains(l, "#1 Stage") || !strings.Contains(l, "\n  #2 One") || !strings.Contains(l, "0 of 3 subtasks ready") || !strings.Contains(l, "after #2, #3") {
		t.Fatalf("list %q", l)
	}
	if g := results[6]; !strings.Contains(g, "1. #2 One") || !strings.Contains(g, "1. #3 Two") || !strings.Contains(g, "2. #4 Three") {
		t.Fatalf("get %q", g)
	}
}

// In a group with a project folder, every member's tools run there, the
// prompt says so, and a task made there works there.
func TestGroupProjectFolder(t *testing.T) {
	var mu sync.Mutex
	var system string
	f := setup(t, ctxStep(func(ctx context.Context, sys string, msgs []agent.Message) agent.Message {
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			return say("ok")
		}
		mu.Lock()
		system = sys
		mu.Unlock()
		return call("tasks", map[string]any{"action": "create", "title": "Fix", "brief": "fix it", "start": false})
	}))
	var ranIn []string
	f.team.Tools = func(b store.Bot, ws string) []tool.Tool {
		mu.Lock()
		ranIn = append(ranIn, ws)
		mu.Unlock()
		return nil
	}
	a := f.bot(t, "A")
	g, _ := f.st.CreateGroup("Proj", "", []string{a.ID})
	dir := t.TempDir()
	if err := f.st.SetGroupFolder(g.ID, dir); err != nil {
		t.Fatal(err)
	}
	f.team.Send(g.ID, "fix the bug", nil, nil)
	f.team.Wait()
	mu.Lock()
	defer mu.Unlock()
	if len(ranIn) == 0 || ranIn[0] != dir {
		t.Fatalf("tools ran in %q, not %s", ranIn, dir)
	}
	if !strings.Contains(system, "works on the project in "+dir) {
		t.Fatalf("system prompt %q", system)
	}
	ks, _ := f.st.Tasks(store.TaskFilter{})
	if len(ks) != 1 || ks[0].Dir != dir {
		t.Fatalf("tasks %+v", ks)
	}
}

// Closed tasks left quiet are archived, a tree at once, never one that an
// open task waits for or one in an open stage; anything new brings one back.
func TestArchiveStale(t *testing.T) {
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message { return say("ok") }))
	a := f.bot(t, "A")
	mk := func(title, parent string, deps ...string) store.Task {
		s := TaskSpec{Title: title, Brief: title, CreatedBy: a.ID, Parent: parent}
		for _, d := range deps {
			s.DependsOn = append(s.DependsOn, DepSpec{Task: d})
		}
		k, err := f.team.CreateTask(s)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	done := mk("Done", "")      // #1: goes
	held := mk("Held", "")      // #2: #3 waits for it
	mk("Waiter", "", "#2")      // #3: open
	stage := mk("Stage", "")    // #4: open, with
	inStage := mk("Part", "#4") // #5 done and
	mk("Other", "#4")           // #6 open
	tree := mk("Tree", "")      // #7, with
	leaf := mk("Leaf", "#7")    // #8: goes with it
	for _, k := range []store.Task{done, held, inStage, leaf} {
		if _, err := f.team.SetTaskStatus(k.ID, store.TaskDone, store.User); err != nil {
			t.Fatal(err)
		}
	}
	get := func(id string) store.Task { k, _ := f.st.Task(id); return k }
	if get(tree.ID).Status != store.TaskDone {
		t.Fatalf("the tree is %s", get(tree.ID).Status)
	}
	if n := f.team.ArchiveStale(7, time.Now()); n != 0 {
		t.Fatalf("%d archived while fresh", n)
	}
	if n := f.team.ArchiveStale(0, time.Now().Add(30*24*time.Hour)); n != 0 {
		t.Fatal("never archives none")
	}
	if n := f.team.ArchiveStale(7, time.Now().Add(8*24*time.Hour)); n != 3 {
		t.Fatalf("%d archived, want #1, #7, #8", n)
	}
	for _, k := range []store.Task{done, tree, leaf} {
		if get(k.ID).Archived == 0 || get(k.ID).ArchivedBy != store.ArchivedAuto {
			t.Errorf("#%d is not archived", k.Num)
		}
	}
	for _, k := range []store.Task{held, stage, inStage} {
		if get(k.ID).Archived != 0 {
			t.Errorf("#%d should stay", k.Num)
		}
	}
	if ks, _ := f.st.Tasks(store.TaskFilter{OnBoard: true}); len(ks) != 5 {
		t.Fatalf("%d on the board", len(ks))
	}
	f.team.CommentTask(done.ID, store.User, "one more thing")
	if get(done.ID).Archived != 0 {
		t.Fatal("a comment brings it back")
	}
	if err := f.team.ArchiveTask(stage.ID, store.User); err == nil {
		t.Fatal("an open task is not archived")
	}
	if err := f.team.UnarchiveTask(tree.ID); err != nil || get(leaf.ID).Archived != 0 {
		t.Fatalf("unarchive: %v, leaf %d", err, get(leaf.ID).Archived)
	}
	if err := f.team.ArchiveTask(tree.ID, store.User); err != nil || get(leaf.ID).ArchivedBy != store.User {
		t.Fatalf("archive: %v, leaf by %q", err, get(leaf.ID).ArchivedBy)
	}
}
