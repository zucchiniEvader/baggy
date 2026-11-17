package team

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/claudecode"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/tool"
)

// ctxStep is a model from a function of its context, system prompt and
// messages; a reply keeps its stop reason.
type ctxStep func(ctx context.Context, system string, msgs []agent.Message) agent.Message

func (m ctxStep) Call(ctx context.Context, system string, msgs []agent.Message, _ []tool.Tool, _ func(agent.Event)) agent.Message {
	out := m(ctx, system, msgs)
	out.Role = agent.RoleAssistant
	if out.StopReason == "" {
		out.StopReason = agent.StopEnd
	}
	return out
}

func isWorker(system string) bool { return strings.Contains(system, "working on task #") }

func finish(outcome, summary string) agent.Message {
	return call("finish_task", map[string]string{"outcome": outcome, "summary": summary})
}

// waitFor polls until ok or a few seconds pass.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (f *fixture) task(t *testing.T) store.Task {
	t.Helper()
	ks, err := f.st.Tasks(store.TaskFilter{})
	if err != nil || len(ks) != 1 {
		t.Fatalf("tasks %v %v", ks, err)
	}
	return ks[0]
}

// status is the one task's status, "" while there is none.
func (f *fixture) status() string {
	ks, _ := f.st.Tasks(store.TaskFilter{})
	if len(ks) != 1 {
		return ""
	}
	return ks[0].Status
}

func TestTaskRunsReportsAndCarriesOnFromAComment(t *testing.T) {
	var mu sync.Mutex
	var seen [][]string // each worker call: the texts of its messages
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		if isWorker(system) {
			var texts []string
			for _, m := range msgs {
				texts = append(texts, textOf(m))
			}
			mu.Lock()
			seen = append(seen, texts)
			mu.Unlock()
			if msgs[len(msgs)-1].Role == agent.RoleTool {
				return say("")
			}
			if strings.Contains(last(msgs), "use tabs") {
				return finish("done", "switched to tabs")
			}
			return finish("done", "wrote the formatter")
		}
		l := last(msgs)
		switch {
		case msgs[len(msgs)-1].Role == agent.RoleTool:
			return say("on it")
		case strings.HasPrefix(l, "[Task #"):
			return say("relayed: " + strings.SplitN(l, "\n", 2)[0])
		}
		return call("tasks", map[string]any{"action": "create", "title": "Formatter", "brief": "write a formatter"})
	}))
	f.team.StartTasks()
	a := f.bot(t, "A")
	dm, _ := f.st.DMOf(a.ID)
	f.team.Send(dm.ID, "make a formatter", nil, nil)
	waitFor(t, "the report", func() bool { return f.status() == store.TaskReview })
	f.team.Wait()

	k := f.task(t)
	if k.Num != 1 || k.BotID != a.ID || k.CreatedBy != a.ID || k.ChatID != dm.ID || k.Summary != "wrote the formatter" {
		t.Fatalf("task %+v", k)
	}
	got := f.texts(t, dm.ID)
	if end := got[len(got)-1]; !strings.Contains(end, `relayed: [Task #1 "Formatter"`) || !strings.Contains(end, "ready for review") {
		t.Fatalf("transcript %q", got)
	}
	mu.Lock()
	if len(seen[0]) != 1 || !strings.Contains(seen[0][0], "write a formatter") {
		t.Fatalf("the worker saw %q, not just its brief", seen[0])
	}
	first := len(seen)
	mu.Unlock()

	// The user's comment carries it on in the same session.
	how, err := f.team.CommentTask(k.ID, store.User, "use tabs")
	if err != nil || !strings.Contains(how, "carries on") {
		t.Fatalf("comment: %q %v", how, err)
	}
	waitFor(t, "the second report", func() bool {
		ks, _ := f.st.Tasks(store.TaskFilter{})
		return len(ks) == 1 && ks[0].Summary == "switched to tabs"
	})
	f.team.Wait()
	mu.Lock()
	again := seen[first]
	mu.Unlock()
	if len(again) < 3 || !strings.Contains(again[0], "write a formatter") || !strings.Contains(again[len(again)-1], "use tabs") {
		t.Fatalf("the carried-on run saw %q", again)
	}
	runs, _ := f.st.TaskRuns(k.ID)
	if len(runs) != 2 || runs[1].Continues != runs[0].ID || runs[0].Status != store.RunDone || runs[1].Status != store.RunDone {
		t.Fatalf("runs %+v", runs)
	}
	if _, err := f.team.SetTaskStatus(k.ID, store.TaskDone, store.User); err != nil {
		t.Fatal(err)
	}
	if k := f.task(t); k.Status != store.TaskDone {
		t.Fatalf("accepted task is %s", k.Status)
	}
	if how, _ := f.team.CommentTask(k.ID, store.User, "thanks"); !strings.Contains(how, "kept") {
		t.Fatalf("a comment on a done task: %q", how)
	}
}

func TestTaskWithoutFinishIsNudgedThenFails(t *testing.T) {
	var mu sync.Mutex
	nudged := 0
	answer := "done after all"
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		if !isWorker(system) {
			return say("ok")
		}
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			return say("")
		}
		if strings.Contains(last(msgs), "without calling finish_task") {
			mu.Lock()
			nudged++
			a := answer
			mu.Unlock()
			if a != "" {
				return finish("done", a)
			}
		}
		return say("I looked around")
	}))
	f.team.StartTasks()
	a := f.bot(t, "A")
	dm, _ := f.st.DMOf(a.ID)
	k, err := f.team.CreateTask(TaskSpec{Title: "One", Brief: "do one", CreatedBy: store.User, Bot: a.ID, Chat: dm.ID, Start: true})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "review", func() bool { k, _ := f.st.Task(k.ID); return k.Status == store.TaskReview })

	mu.Lock()
	answer = ""
	mu.Unlock()
	k2, _ := f.team.CreateTask(TaskSpec{Title: "Two", Brief: "do two", CreatedBy: store.User, Bot: a.ID, Chat: dm.ID, Start: true})
	waitFor(t, "failure", func() bool { k, _ := f.st.Task(k2.ID); return k.Status == store.TaskFailed })
	f.team.Wait()
	mu.Lock()
	defer mu.Unlock()
	if nudged != 2 {
		t.Fatalf("nudged %d times", nudged)
	}
	runs, _ := f.st.TaskRuns(k2.ID)
	if runs[0].Reason != "it ended without finish_task" {
		t.Fatalf("run %+v", runs[0])
	}
	if got := f.texts(t, dm.ID); !strings.Contains(strings.Join(got, "\n"), `[Task #2 "Two" failed: it ended without finish_task.]`) {
		t.Fatalf("the chat did not hear: %q", got)
	}
}

func TestTaskSlotsStopAndRerun(t *testing.T) {
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		if !isWorker(system) {
			return say("ok")
		}
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			return say("")
		}
		if strings.Contains(textOf(msgs[0]), "slow") && !strings.Contains(last(msgs), "stopped") {
			<-ctx.Done()
			return agent.Message{StopReason: agent.StopAborted}
		}
		return finish("done", "quick")
	}))
	f.team.TaskSlots = func() int { return 1 }
	f.team.StartTasks()
	a := f.bot(t, "A")
	dm, _ := f.st.DMOf(a.ID)
	slow, _ := f.team.CreateTask(TaskSpec{Title: "Slow", Brief: "slow work", CreatedBy: store.User, Bot: a.ID, Chat: dm.ID, Start: true})
	waitFor(t, "the slow run", func() bool { _, ok := f.team.TaskLive(slow.ID); return ok })
	quick, _ := f.team.CreateTask(TaskSpec{Title: "Quick", Brief: "quick work", CreatedBy: store.User, Bot: a.ID, Chat: dm.ID, Start: true})
	if w := f.team.TaskWaiting(quick.ID); !strings.Contains(w, "slot") {
		t.Fatalf("the second task should wait for a slot, says %q", w)
	}
	if err := f.team.StopTask(slow.ID, store.User); err != nil {
		t.Fatal(err)
	}
	if k, _ := f.st.Task(slow.ID); k.Status != store.TaskBlocked {
		t.Fatalf("a stopped task is %s", k.Status)
	}
	waitFor(t, "the quick task", func() bool { k, _ := f.st.Task(quick.ID); return k.Status == store.TaskReview })
	f.team.Wait()

	// A comment carries the stopped one on; it is told it was stopped.
	if _, err := f.team.CommentTask(slow.ID, store.User, "go on"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the slow task again", func() bool { k, _ := f.st.Task(slow.ID); return k.Status == store.TaskReview })
	f.team.Wait()
	msgs, _ := f.st.TaskMessages(slow.ID)
	if len(msgs) < 3 {
		t.Fatalf("session %d messages", len(msgs))
	}
	// A rerun forgets the session.
	if _, err := f.team.RerunTask(slow.ID, store.User); err != nil {
		t.Fatal(err)
	}
	f.team.StopTask(slow.ID, store.User)
	f.team.Wait()
	msgs, _ = f.st.TaskMessages(slow.ID)
	if len(msgs) == 0 || !strings.HasPrefix(textOf(msgs[0]), "Task #1: Slow") {
		t.Fatalf("the rerun's session starts with %q", textOf(msgs[0]))
	}
	for _, m := range msgs {
		if strings.Contains(textOf(m), "go on") {
			t.Fatal("the rerun remembers the old session")
		}
	}
}

func TestTaskCarriesOnAfterARestart(t *testing.T) {
	dir := t.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := st.CreateBot(store.Bot{Name: "A"})
	dm, _ := st.DMOf(b.ID)
	k, _ := st.CreateTask(store.Task{Title: "Long", Brief: "long work", Status: store.TaskRunning, BotID: b.ID, CreatedBy: store.User, ChatID: dm.ID, Dir: st.WorkDir(b)})
	os.MkdirAll(k.Dir, 0o755)
	r, _ := st.AddTaskRun(k.ID, "")
	r.Status, r.Started = store.RunRunning, time.Now().UnixMilli()
	st.UpdateTaskRun(r)
	st.AppendTaskMessages(k.ID, textMessage("Task #1: Long\n\nlong work"), agent.Message{Role: agent.RoleAssistant, StopReason: agent.StopEnd, Parts: []agent.Part{{Kind: agent.PartText, Text: "halfway"}}})

	var mu sync.Mutex
	var got string
	tm := &Team{Store: st, Model: func(store.Bot) (agent.Model, error) {
		return ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
			if !isWorker(system) {
				return say("ok")
			}
			if msgs[len(msgs)-1].Role == agent.RoleTool {
				return say("")
			}
			mu.Lock()
			got = last(msgs)
			mu.Unlock()
			return finish("done", "finished the rest")
		}), nil
	}}
	tm.StartTasks()
	waitFor(t, "the carried-on run", func() bool { k, _ := st.Task(k.ID); return k.Status == store.TaskReview })
	tm.Wait()
	runs, _ := st.TaskRuns(k.ID)
	if len(runs) != 2 || runs[0].Status != store.RunFailed || runs[0].Reason != "restart" || runs[1].Continues != runs[0].ID {
		t.Fatalf("runs %+v", runs)
	}
	mu.Lock()
	defer mu.Unlock()
	if !strings.Contains(got, "The app restarted") {
		t.Fatalf("the run was told %q", got)
	}
	st.Close()
}

func TestTaskWorktree(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.email=t@t", "-c", "user.name=t", "commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message { return say("ok") }))
	a := f.bot(t, "A")
	k, err := f.team.CreateTask(TaskSpec{Title: "Branch", Brief: "work on a branch", CreatedBy: a.ID, Folder: repo, Worktree: true})
	if err != nil {
		t.Fatal(err)
	}
	if k.Repo != repo || k.Branch != "baggy/task-1" || k.Dir != filepath.Join(f.st.Dir(), "worktrees", "task-1") {
		t.Fatalf("task %+v", k)
	}
	if k.Status != store.TaskBacklog || isGitRepo(k.Dir) {
		t.Fatalf("a task not started is %s, its worktree made: %v", k.Status, isGitRepo(k.Dir))
	}
	f.team.StartTasks()
	f.team.SetTaskStatus(k.ID, store.TaskQueued, store.User)
	waitFor(t, "the worktree", func() bool { return isGitRepo(k.Dir) })
	waitFor(t, "the run to end", func() bool { return f.status() == store.TaskFailed })
	if _, err := f.team.CreateTask(TaskSpec{Title: "No", Brief: "x", CreatedBy: a.ID, Folder: t.TempDir(), Worktree: true}); err == nil {
		t.Fatal("a worktree of a folder that is not a checkout should be refused")
	}
}

func TestCoordinatorAssignsAndNeverDoesTasks(t *testing.T) {
	var mu sync.Mutex
	var chefSaw []string
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		who := whoRe.FindStringSubmatch(system)[1]
		l := last(msgs)
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			if isWorker(system) {
				return say("")
			}
			return say("ok: " + l)
		}
		switch {
		case isWorker(system):
			return finish("done", "the parser is in parse.go")
		case who == "Chef" && strings.Contains(l, "write a parser"):
			// It may not create a task; it assigns.
			if strings.Contains(l, "try create") {
				return call("tasks", map[string]any{"action": "create", "title": "Parser", "brief": "write it"})
			}
			return call("tasks", map[string]any{"action": "assign", "bot": "Coder", "text": "Write a parser in parse.go."})
		case who == "Chef":
			mu.Lock()
			chefSaw = append(chefSaw, l)
			mu.Unlock()
			return say("noted")
		case who == "Coder" && strings.HasPrefix(l, "[Message from Chef") || who == "Coder" && strings.Contains(l, "[Assignment asg-"):
			id := assignRe.FindStringSubmatch(l)[1]
			return call("tasks", map[string]any{"action": "create", "title": "Parser", "brief": "Write a parser in parse.go.", "assignment": id})
		}
		return say("?")
	}))
	f.team.StartTasks()
	chef, _ := f.st.CreateBot(store.Bot{Name: "Chef", Description: "Chef plans.", Template: "chef"})
	coder := f.bot(t, "Coder")
	chefDM, _ := f.st.DMOf(chef.ID)

	if _, err := f.team.CreateTask(TaskSpec{Title: "X", Brief: "x", Bot: chef.ID, CreatedBy: store.User, Chat: chefDM.ID}); err == nil {
		t.Fatal("Chef took on a task")
	}
	f.team.Send(chefDM.ID, "write a parser, try create", nil, nil)
	f.team.Wait()
	if got := strings.Join(f.texts(t, chefDM.ID), "\n"); !strings.Contains(got, `must be one of ["assign"`) || f.status() != "" {
		t.Fatalf("Chef created a task: %q", got)
	}

	f.team.Send(chefDM.ID, "write a parser", nil, nil)
	waitFor(t, "the report", func() bool { return f.status() == store.TaskReview })
	f.team.Wait()
	k := f.task(t)
	if k.BotID != coder.ID || k.CreatedBy != coder.ID || k.AssignedBy != chef.ID || k.ChatID != chefDM.ID {
		t.Fatalf("task %+v", k)
	}
	mu.Lock()
	defer mu.Unlock()
	if !containsPrefix(chefSaw, `[Task #1 "Parser"`) {
		t.Fatalf("Chef heard %q", chefSaw)
	}
	if ks, _ := f.st.Tasks(store.TaskFilter{Bot: chef.ID}); len(ks) != 1 {
		t.Fatal("Chef's list does not hold the task it assigned")
	}
	// Another bot cannot take on Coder's assignment.
	other := f.bot(t, "Other")
	as, _ := f.st.AddAssignment(store.Assignment{By: chef.ID, To: coder.ID, Chat: chefDM.ID, Text: "x"})
	if _, err := f.team.CreateTask(TaskSpec{Title: "Y", Brief: "y", CreatedBy: other.ID, Assignment: as.ID}); err == nil {
		t.Fatal("another bot took on the assignment")
	}
	if _, err := f.team.CreateTask(TaskSpec{Title: "Again", Brief: "y", CreatedBy: coder.ID, Assignment: k.Assignment}); err == nil || !strings.Contains(err.Error(), "taken on already") {
		t.Fatalf("an assignment taken on twice: %v", err)
	}
}

var assignRe = regexp.MustCompile(`\[Assignment (asg-[0-9a-f]+)`)

func containsPrefix(xs []string, p string) bool {
	for _, x := range xs {
		if strings.HasPrefix(x, p) {
			return true
		}
	}
	return false
}

func TestCoordinatorAssignsInAGroup(t *testing.T) {
	f := setup(t, ctxStep(func(ctx context.Context, system string, msgs []agent.Message) agent.Message {
		who := whoRe.FindStringSubmatch(system)[1]
		if msgs[len(msgs)-1].Role == agent.RoleTool {
			if isWorker(system) {
				return say("")
			}
			return say(who + " did it")
		}
		if isWorker(system) {
			return finish("done", "built it")
		}
		all := ""
		for _, m := range msgs {
			all += textOf(m) + "\n"
		}
		switch {
		case who == "Chef" && strings.Contains(all, `[Task #1 "Build"`):
			return say("Build is ready for review.")
		case who == "Chef" && strings.Contains(all, "build it") && !strings.Contains(all, "[Assignment"):
			return call("tasks", map[string]any{"action": "assign", "bot": "Coder", "text": "Build it."})
		case who == "Coder" && strings.Contains(all, "[Assignment asg-") && !strings.Contains(all, "Coder did it"):
			id := assignRe.FindStringSubmatch(all)[1]
			return call("tasks", map[string]any{"action": "create", "title": "Build", "brief": "Build it.", "assignment": id})
		}
		return say("PASS")
	}))
	f.team.StartTasks()
	chef, _ := f.st.CreateBot(store.Bot{Name: "Chef", Description: "Chef plans.", Template: "chef"})
	coder := f.bot(t, "Coder")
	g, err := f.st.CreateGroup("Team", "", []string{chef.ID, coder.ID})
	if err != nil {
		t.Fatal(err)
	}
	f.team.Send(g.ID, "build it", []string{chef.ID}, nil)
	waitFor(t, "the review", func() bool { return f.status() == store.TaskReview })
	f.team.Wait()
	k := f.task(t)
	if k.ChatID != g.ID || k.AssignedBy != chef.ID || k.BotID != coder.ID {
		t.Fatalf("task %+v", k)
	}
	got := strings.Join(f.texts(t, g.ID), "\n")
	if !strings.Contains(got, "Chef: Build is ready for review.") {
		t.Fatalf("group: %q", got)
	}
}

func TestCoordinatorHasNoDelegateOrClaudeCode(t *testing.T) {
	var mu sync.Mutex
	got := map[string][]string{}
	f := setup(t, modelFunc(func(system string, msgs []agent.Message, tools []tool.Tool) agent.Message {
		var names []string
		for _, tl := range tools {
			names = append(names, tl.Name())
		}
		mu.Lock()
		got[whoRe.FindStringSubmatch(system)[1]] = names
		mu.Unlock()
		return say("hi")
	}))
	f.team.ClaudeCode = claudecode.NewManager()
	chef, _ := f.st.CreateBot(store.Bot{Name: "Chef", Description: "Plans.", Template: "chef", ClaudeCode: true})
	eng, _ := f.st.CreateBot(store.Bot{Name: "Eng", Description: "Builds.", ClaudeCode: true})
	for _, b := range []store.Bot{chef, eng} {
		dm, _ := f.st.DMOf(b.ID)
		f.team.Send(dm.ID, "hello", nil, nil)
	}
	f.team.Wait()
	mu.Lock()
	defer mu.Unlock()
	for _, name := range []string{"delegate", "claude_code"} {
		if contains(got["Chef"], name) {
			t.Errorf("Chef has %s", name)
		}
		if !contains(got["Eng"], name) {
			t.Errorf("Eng lacks %s", name)
		}
	}
	if !contains(got["Chef"], "tasks") || !contains(got["Chef"], "message_bot") {
		t.Errorf("Chef's tools %q", got["Chef"])
	}
}
