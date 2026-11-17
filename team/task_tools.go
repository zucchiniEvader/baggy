package team

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/claudecode"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/tool"
)

// workerTaskTools are what a task's executor has besides its own tools:
// finish_task, task_note, and claude_code when the task hands its coding to
// Claude Code.
func (t *Team) workerTaskTools(l *taskLive, k store.Task, role store.Bot, chat store.Chat) []tool.Tool {
	tools := []tool.Tool{
		Func{N: "finish_task", D: "End this run of the task with your report, the only thing that reaches anyone. outcome done: the work is ready for the user to review; summary says what you did, where (files, branch, links), how you checked it, and what is left. outcome blocked: you cannot go on without the user; summary says exactly what you need. Call it once, last.",
			S: `{"type":"object","properties":{"outcome":{"type":"string","enum":["done","blocked"]},"summary":{"type":"string"}},"required":["outcome","summary"],"additionalProperties":false}`,
			F: func(ctx context.Context, raw json.RawMessage) tool.Result {
				var a struct{ Outcome, Summary string }
				json.Unmarshal(raw, &a)
				if strings.TrimSpace(a.Summary) == "" {
					return errResult("the summary is empty: say what you did, or what you need")
				}
				if a.Outcome != "done" && a.Outcome != "blocked" {
					return errResult("outcome is done or blocked")
				}
				l.mu.Lock()
				l.finish = &taskFinish{outcome: a.Outcome, summary: strings.TrimSpace(a.Summary)}
				l.mu.Unlock()
				return tool.Result{Text: "Reported. End your turn now, without another word."}
			}},
		Func{N: "task_note", D: "Put a short line on the task's timeline for the user: a decision you made, a finding worth keeping. Not a report (finish_task is), and not for every step.",
			S: `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`,
			F: func(ctx context.Context, raw json.RawMessage) tool.Result {
				var a struct{ Text string }
				json.Unmarshal(raw, &a)
				if strings.TrimSpace(a.Text) == "" {
					return errResult("empty note")
				}
				if _, err := t.Store.AddTaskEvent(k.ID, role.ID, store.EventNote, strings.TrimSpace(a.Text)); err != nil {
					return errResult("%v", err)
				}
				t.emitTask(k)
				return tool.Result{Text: "Noted."}
			}},
	}
	if k.ClaudeCode && t.ClaudeCode != nil {
		tools = append(tools, t.taskClaudeCode(l, k, role, chat))
	}
	return tools
}

// taskClaudeCode is claude_code inside a task: it waits for Claude Code to
// end and keeps its session on the task, so a later run carries on there.
func (t *Team) taskClaudeCode(l *taskLive, k store.Task, role store.Bot, chat store.Chat) tool.Tool {
	m := t.ClaudeCode
	return Func{N: "claude_code", D: "Hand a coding request to Claude Code, the user's coding agent, in the task's folder (" + k.Dir + "): it reads the code, edits files and runs commands. The call waits until it is done and returns its report. Requests continue the task's Claude Code conversation; new_session starts a fresh one. Write each request in full: the goal, the files or area, the constraints, how to check it.",
		S: `{"type":"object","properties":{"task":{"type":"string","description":"the request"},"new_session":{"type":"boolean"}},"required":["task"],"additionalProperties":false}`,
		F: func(ctx context.Context, raw json.RawMessage) tool.Result {
			var a struct {
				Task       string
				NewSession bool `json:"new_session"`
			}
			json.Unmarshal(raw, &a)
			cur, err := t.Store.Task(k.ID)
			if err != nil {
				return errResult("%v", err)
			}
			resume := cur.Session
			if a.NewSession {
				resume = ""
			}
			r, err := m.Start(claudecode.Options{Chat: "task:" + k.ID, Bot: role.ID, Dir: k.Dir, Task: a.Task, Resume: resume,
				Approve: t.claudeCodeApprove(role, chat)})
			if err != nil {
				return errResult("%v", err)
			}
			// Its steps show as the task's while it works.
			stop := make(chan struct{})
			go func() {
				tick := time.NewTicker(2 * time.Second)
				defer tick.Stop()
				seen := 0
				for {
					select {
					case <-stop:
						return
					case <-tick.C:
						steps := r.Steps()
						if len(steps) > seen {
							l.mu.Lock()
							for _, s := range steps[seen:] {
								l.steps = append(l.steps, "claude_code · "+s.Tool+" "+oneLine(s.Summary, 80))
							}
							l.mu.Unlock()
							seen = len(steps)
							t.emitTask(k)
						}
					}
				}
			}()
			if !r.Wait(ctx, 0) {
				r.Stop("the task's run ended")
				r.Wait(context.Background(), 10*time.Second)
			}
			close(stop)
			if s := r.Session(); s != "" {
				if cur, err := t.Store.Task(k.ID); err == nil {
					cur.Session = s
					t.Store.UpdateTask(cur)
				}
			}
			report := ClaudeCodeReport(r)
			if r.Stopped() || !strings.HasPrefix(report, "[Claude Code finished") {
				return tool.Result{Text: report, IsError: true}
			}
			return tool.Result{Text: report}
		}}
}

// tasksTool is a chat bot's way to the tasks: hand work off as a task, see
// how tasks stand, comment, accept, stop, start over. A coordinator has no
// create: it assigns the work to a teammate, who creates its own task.
func (t *Team) tasksTool(b store.Bot, chat store.Chat, r *run) tool.Tool {
	coord := t.coordinates(b)
	desc := "Tasks are work done on its own, outside this chat, in a session of its own that outlives the chat and a restart; the report comes back here when it is done or blocked. For work of many steps or long, or that the user should review; quick things you do here. " +
		"create: title, and a brief for someone who has not seen this chat (goal, decisions, where, how to check it); bot: a teammate to do it (you when left out); folder: a full path (your working folder when left out); worktree: true works on a branch of its own in a git worktree; claude_code: false keeps the coding off Claude Code; start: false leaves it in the backlog; assignment: the id an assignment you were given names, when you take it on (then you do it yourself, and its report goes to whoever assigned it). " +
		"Work in steps is a tree: depends_on makes a task wait until those are in review (or done, with require_done), and tasks that wait for nothing run side by side; parent makes it a subtask. A task with subtasks does not run: it is a stage, its status comes from them, it reports once they are all ready, and waiting for it is waiting for all of them. Make a stage with start: false, then its subtasks under it. edit changes parent (\"none\" for none), adds depends_on, or drops remove_depends_on. " +
		"comment reaches a run at work, or carries on a task in review, blocked or failed, in its session. accept marks it done; rerun starts over in a new session. Name a task by id or #number."
	actions := `"create","list","get","comment","accept","cancel","stop","start","rerun","edit"`
	if coord {
		desc = "You coordinate the tasks: work done on its own, outside any chat, in a session of its own that outlives the chat and a restart. You never create or do a task yourself. " +
			"assign: give work to a teammate (bot) with text written for someone who has not seen this chat (the goal, what is decided, where, how to check it); the teammate takes it on as a task of its own, and the task's report comes back to you here. In a group the assignment is posted there for the member; else it goes to the teammate's direct chat. " +
			"For work in stages or steps, ask in the text for a task tree: a stage task (start: false) with subtasks under it, and depends_on where one step needs another's work. " +
			"list (every open task; all: closed ones too), get, comment (reaches a run at work, or carries on a task in review, blocked or failed, in its session), accept (done; a stage with every subtask), cancel, stop, start (one in the backlog), rerun (over, in a new session), edit (title, brief, parent, depends_on, remove_depends_on). Name a task by id or #number."
		actions = `"assign","list","get","comment","accept","cancel","stop","start","rerun","edit"`
	}
	return Func{N: "tasks", D: desc,
		S: `{"type":"object","properties":{
"action":{"type":"string","enum":[` + actions + `]},
"task":{"type":"string","description":"id or #number, for every action but create, assign and list"},
"title":{"type":"string"},"brief":{"type":"string"},
"bot":{"type":"string","description":"create or assign: the teammate (id or name)"},
"folder":{"type":"string"},"worktree":{"type":"boolean"},"claude_code":{"type":"boolean"},"start":{"type":"boolean"},
"assignment":{"type":"string"},
"parent":{"type":"string","description":"create or edit: the stage it is a subtask of (id or #number)"},
"depends_on":{"type":"array","items":{"type":"object","properties":{"task":{"type":"string"},"require_done":{"type":"boolean"}},"required":["task"],"additionalProperties":false},"description":"create or edit: tasks to wait for"},
"remove_depends_on":{"type":"array","items":{"type":"string"},"description":"edit: tasks to wait for no more"},
"text":{"type":"string","description":"comment or assign: what to say"},
"all":{"type":"boolean","description":"list: closed tasks too, and every bot's"}
},"required":["action"],"additionalProperties":false}`,
		F: func(ctx context.Context, raw json.RawMessage) tool.Result {
			var a struct {
				Action, Task, Title, Brief, Bot, Folder, Text, Assignment, Parent string
				Worktree, All                                                     bool
				ClaudeCode                                                        *bool `json:"claude_code"`
				Start                                                             *bool
				DependsOn                                                         []DepSpec `json:"depends_on"`
				RemoveDependsOn                                                   []string  `json:"remove_depends_on"`
			}
			json.Unmarshal(raw, &a)
			if coord && a.Action == "create" {
				return errResult("you coordinate and do not create tasks: assign the work to a teammate (action assign)")
			}
			switch a.Action {
			case "assign":
				if !coord {
					return errResult("only a coordinator assigns: create the task, with bot for a teammate")
				}
				return t.assign(b, chat, r, a.Bot, a.Text)
			case "create":
				exec := b.ID
				if strings.TrimSpace(a.Bot) != "" {
					role, err := t.findBot(a.Bot)
					if err != nil {
						return errResult("%v", err)
					}
					exec = role.ID
				}
				start := a.Start == nil || *a.Start
				k, err := t.CreateTask(TaskSpec{Title: a.Title, Brief: a.Brief, Bot: exec, CreatedBy: b.ID, Chat: chat.ID,
					Folder: a.Folder, Worktree: a.Worktree, ClaudeCode: a.ClaudeCode, Start: start, Assignment: a.Assignment,
					Parent: a.Parent, DependsOn: a.DependsOn})
				if err != nil {
					return errResult("%v", err)
				}
				text := fmt.Sprintf("Created task #%d (%s), done by %s in %s", k.Num, k.ID, t.authorName(k.BotID), k.Dir)
				if k.AssignedBy != "" {
					text += ", for " + t.authorName(k.AssignedBy) + "'s assignment"
				}
				if k.Branch != "" {
					text += " on branch " + k.Branch
				}
				if k.Parent != "" {
					if p, err := t.Store.Task(k.Parent); err == nil {
						text += fmt.Sprintf(", a subtask of #%d", p.Num)
					}
				}
				if w := t.TaskWaiting(k.ID); w != "" {
					text += "; it " + strings.TrimPrefix(w, "it ")
				}
				if k.Parent != "" && start {
					text += ". It works in the background and reports with its stage, once every subtask is ready: add the rest, then end your turn."
				} else if start {
					if k.AssignedBy != "" {
						text += ". It works in the background and its report goes to " + t.authorName(k.AssignedBy) + ", so do not poll. Say in a line that you took it on, then end your turn."
					} else {
						text += ". It works in the background; its report comes to this chat when it is done or blocked, so do not poll. Tell the user it is under way, then end your turn."
					}
				} else {
					text += ". It waits in the backlog until it is started."
				}
				return tool.Result{Text: text}
			case "list":
				f := store.TaskFilter{Open: !a.All}
				if !a.All && !coord {
					f.Bot = b.ID
				}
				ks, err := t.Store.Tasks(f)
				if err != nil {
					return errResult("%v", err)
				}
				if len(ks) == 0 {
					return tool.Result{Text: "No tasks."}
				}
				var lines []string
				for _, k := range treeOrder(ks) {
					lines = append(lines, strings.Repeat("  ", depthIn(ks, k))+t.taskLine(k))
				}
				return tool.Result{Text: strings.Join(lines, "\n")}
			}
			k, err := t.findTask(a.Task)
			if err != nil {
				return errResult("%v", err)
			}
			switch a.Action {
			case "get":
				return tool.Result{Text: t.describeTask(k)}
			case "comment":
				how, err := t.CommentTask(k.ID, b.ID, a.Text)
				if err != nil {
					return errResult("%v", err)
				}
				return tool.Result{Text: fmt.Sprintf("Commented on #%d: %s.", k.Num, how)}
			case "accept", "cancel":
				status := store.TaskDone
				if a.Action == "cancel" {
					status = store.TaskCancelled
				}
				if _, err := t.SetTaskStatus(k.ID, status, b.ID); err != nil {
					return errResult("%v", err)
				}
				return tool.Result{Text: fmt.Sprintf("#%d is %s.", k.Num, status)}
			case "start":
				k, err := t.SetTaskStatus(k.ID, store.TaskQueued, b.ID)
				if err != nil {
					return errResult("%v", err)
				}
				return tool.Result{Text: fmt.Sprintf("#%d is %s; its report comes here.", k.Num, k.Status)}
			case "stop":
				if err := t.StopTask(k.ID, b.ID); err != nil {
					return errResult("%v", err)
				}
				return tool.Result{Text: fmt.Sprintf("Stopped #%d. A comment carries it on.", k.Num)}
			case "rerun":
				k, err := t.RerunTask(k.ID, b.ID)
				if err != nil {
					return errResult("%v", err)
				}
				return tool.Result{Text: fmt.Sprintf("#%d starts over in a new session (%s).", k.Num, k.Status)}
			case "edit":
				if a.Title != "" || a.Brief != "" {
					if a.Title != "" {
						k.Title = a.Title
					}
					if a.Brief != "" {
						k.Brief = a.Brief
					}
					if _, err := t.Store.UpdateTask(k); err != nil {
						return errResult("%v", err)
					}
					t.Store.AddTaskEvent(k.ID, b.ID, store.EventStatus, "Edited.")
					t.emitTask(k)
				}
				if p := strings.TrimSpace(a.Parent); p != "" {
					if p == "none" {
						p = ""
					}
					if _, err := t.SetTaskParent(k.ID, p, b.ID); err != nil {
						return errResult("%v", err)
					}
				}
				for _, d := range a.DependsOn {
					if err := t.AddTaskDep(k.ID, d.Task, d.RequireDone, b.ID); err != nil {
						return errResult("%v", err)
					}
				}
				for _, on := range a.RemoveDependsOn {
					if err := t.RemoveTaskDep(k.ID, on, b.ID); err != nil {
						return errResult("%v", err)
					}
				}
				t.pumpTasks()
				return tool.Result{Text: fmt.Sprintf("Saved #%d. A run at work keeps the brief it started with; a comment tells it.", k.Num)}
			}
			return errResult("unknown action %q", a.Action)
		}}
}

// taskLine is a task in a line: number, title, status, who does it.
func (t *Team) taskLine(k store.Task) string {
	line := fmt.Sprintf("#%d %s · %s · %s (%s)", k.Num, k.Title, k.Status, t.authorName(k.BotID), k.ID)
	if k.Archived != 0 {
		line += " · archived"
	}
	if g, err := LoadGraph(t.Store); err == nil {
		line += graphLine(g, k)
	}
	if l, ok := t.TaskLive(k.ID); ok {
		line += fmt.Sprintf(" · working %s, %d steps", l.Took.Round(time.Second), l.StepsIn)
	}
	if w := t.TaskWaiting(k.ID); w != "" {
		line += " · " + w
	}
	return line
}

// describeTask is a task in full for a bot: the brief, where, the last
// report, its runs and its timeline.
func (t *Team) describeTask(k store.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\nFolder: %s", t.taskLine(k), k.Dir)
	if k.Branch != "" {
		fmt.Fprintf(&b, " (worktree of %s, branch %s)", k.Repo, k.Branch)
	}
	if k.ClaudeCode {
		b.WriteString("\nThe coding goes to Claude Code.")
	}
	b.WriteString("\n\nBrief:\n" + k.Brief)
	if g, err := LoadGraph(t.Store); err == nil {
		b.WriteString(t.describeGraph(g, k))
	}
	if k.Summary != "" {
		b.WriteString("\n\nLast report:\n" + clipReport(k.Summary))
	}
	if l, ok := t.TaskLive(k.ID); ok && len(l.Steps) > 0 {
		b.WriteString("\n\nRecent steps:\n" + strings.Join(l.Steps, "\n"))
	}
	if runs, _ := t.Store.TaskRuns(k.ID); len(runs) > 0 {
		b.WriteString("\n\nRuns:")
		for i, r := range runs[max(0, len(runs)-5):] {
			fmt.Fprintf(&b, "\n%d. %s", i+1, r.Status)
			if r.Reason != "" {
				b.WriteString(" (" + r.Reason + ")")
			}
			if r.Started > 0 {
				b.WriteString(", " + fromMS(r.Started).Format("Jan 2 15:04"))
			}
			if r.Steps > 0 {
				fmt.Fprintf(&b, ", %d steps", r.Steps)
			}
		}
	}
	if evs, _ := t.Store.TaskEvents(k.ID, 0); len(evs) > 0 {
		b.WriteString("\n\nTimeline:")
		for _, e := range evs[max(0, len(evs)-15):] {
			fmt.Fprintf(&b, "\n- %s · %s · %s", fromMS(e.Created).Format("Jan 2 15:04"), t.authorName(e.Author), oneLine(e.Text, 300))
		}
	}
	return b.String()
}

// TasksPrompt is the Tasks section of a bot's system prompt: when to use a
// task, and its open ones; for a coordinator, how it assigns, and every
// open task.
func (t *Team) TasksPrompt(b store.Bot) string {
	var s strings.Builder
	f := store.TaskFilter{Bot: b.ID, Open: true}
	head := "\n\nOpen tasks you made or do:"
	if t.coordinates(b) {
		s.WriteString("## Tasks\n\nYou coordinate: you never create or do a task yourself. Work of many steps, long, or for the user to review goes to the teammate suited to it with tasks assign, written in full; the teammate takes it on as a task of its own, which runs on its own in a session that outlives the chat and a restart, and its report comes back to you here. Check what matters in a report before you tell the user; their changes go back as a comment on the task, and you accept, stop or cancel tasks for them.")
		f.Bot, head = "", "\n\nOpen tasks:"
	} else {
		s.WriteString("## Tasks\n\nWork that takes many steps or a long time, or that the user should review before it counts, goes into a task (the tasks tool) rather than this turn: it runs on its own in a session that outlives the chat and a restart, and its report comes back here when it is done or blocked. Agree on what it is with the user first when it is not clear, write the brief in full, then tell them it is under way. When a report comes, check what matters and tell the user; their changes go back as a comment on the task. Quick things you do here yourself. An assignment you are given (it names an assignment id) you take on with tasks create and that assignment; for work in stages, that task is the stage and the steps are its subtasks, ordered with depends_on.")
	}
	ks, err := t.Store.Tasks(f)
	if err != nil || len(ks) == 0 {
		return s.String()
	}
	s.WriteString(head)
	for i, k := range ks {
		if i == 10 {
			fmt.Fprintf(&s, "\n… and %d more (tasks list)", len(ks)-i)
			break
		}
		fmt.Fprintf(&s, "\n- #%d %s · %s · %s", k.Num, k.Title, k.Status, t.authorName(k.BotID))
	}
	return s.String()
}

// assign is a coordinator's tasks assign: an assignment kept in the store
// and delivered to the teammate, in the group when it is a member of this
// one, else in its direct chat, from which its answer comes back here.
func (t *Team) assign(b store.Bot, chat store.Chat, r *run, ref, text string) tool.Result {
	if strings.TrimSpace(text) == "" {
		return errResult("say what the work is in text")
	}
	to, err := t.findBot(ref)
	if err != nil {
		return errResult("%v", err)
	}
	if to.ID == b.ID {
		return errResult("you coordinate and do not take on tasks: assign it to a teammate")
	}
	if t.coordinates(to) {
		return errResult("%s coordinates too and does not take on tasks", to.Name)
	}
	t.mu.Lock()
	hops := r.hops + 1
	t.mu.Unlock()
	if hops > MaxHops {
		return errResult("refused: %d bot-to-bot messages since the user last spoke; ask the user first", MaxHops)
	}
	as, err := t.Store.AddAssignment(store.Assignment{By: b.ID, To: to.ID, Chat: chat.ID, Text: strings.TrimSpace(text)})
	if err != nil {
		return errResult("%v", err)
	}
	body := fmt.Sprintf("[Assignment %s from %s (id %s)]\n%s\n\n[Take this on as a task of your own: tasks create with assignment %q, the brief written in full from this. You do it yourself, and its report goes to %s. If it is not yours to do, say why instead.]",
		as.ID, b.Name, b.ID, as.Text, as.ID, b.Name)
	msg := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: body}}}
	if chat.Kind == store.Group && member(chat, to.ID) {
		if err := t.deliver(chat.ID, store.System, store.Meta{Mentions: []string{to.ID}, Hops: hops}, msg); err != nil {
			return errResult("%v", err)
		}
		return tool.Result{Text: fmt.Sprintf("Posted assignment %s for %s in this group; it takes it on after your turn, and the task's report comes back here. End your turn.", as.ID, to.Name)}
	}
	dm, err := t.Store.DMOf(to.ID)
	if err != nil {
		return errResult("%v", err)
	}
	if err := t.deliver(dm.ID, b.ID, store.Meta{From: b.ID, Hops: hops, ReplyIn: chat.ID}, msg); err != nil {
		return errResult("%v", err)
	}
	t.mu.Lock()
	r.messaged[to.ID] = true
	t.mu.Unlock()
	return tool.Result{Text: fmt.Sprintf("Assigned %s to %s in its direct chat. Its answer comes back here, and later the task's report: go on, or end your turn.", as.ID, to.Name)}
}

// graphLine is where a task stands in the graph, for its line: the stage it
// is part of, how far its subtasks are, what it waits for.
func graphLine(g *Graph, k store.Task) string {
	var s string
	if p, ok := g.Task(k.Parent); ok && k.Parent != "" {
		s += fmt.Sprintf(" · part of #%d", p.Num)
	}
	if cs := g.Leaves(k.ID); len(cs) > 0 {
		ready, live := 0, 0
		for _, c := range cs {
			if c.Status != store.TaskCancelled {
				live++
				if c.Status == store.TaskReview || c.Status == store.TaskDone {
					ready++
				}
			}
		}
		s += fmt.Sprintf(" · %d of %d subtasks ready", ready, live)
	}
	var after []string
	for _, d := range g.Deps(k.ID) {
		on, _ := g.Task(d.DependsOn)
		after = append(after, fmt.Sprintf("#%d", on.Num))
	}
	if len(after) > 0 {
		s += " · after " + strings.Join(after, ", ")
	}
	return s
}

// describeGraph is a task's place in the graph in full: its stage, what it
// waits for and what waits for it, its subtasks step by step.
func (t *Team) describeGraph(g *Graph, k store.Task) string {
	var b strings.Builder
	if p, ok := g.Task(k.Parent); ok && k.Parent != "" {
		fmt.Fprintf(&b, "\n\nPart of #%d %s (%s).", p.Num, p.Title, p.Status)
	}
	if hs := g.HeldBy(k.ID); len(hs) > 0 {
		b.WriteString("\n\nWaits for:")
		for _, h := range hs {
			on, _ := g.Task(h.DependsOn)
			fmt.Fprintf(&b, "\n- #%d %s (%s): %s", on.Num, on.Title, on.Status, g.State(h.TaskDep))
			if h.RequireDone {
				b.WriteString(", done required")
			}
			if h.Inherited {
				b.WriteString(", through its stage")
			}
		}
	}
	if ds := g.Dependents(k.ID); len(ds) > 0 {
		var names []string
		for _, d := range ds {
			w, _ := g.Task(d.TaskID)
			names = append(names, fmt.Sprintf("#%d", w.Num))
		}
		b.WriteString("\n\nWaited for by " + strings.Join(names, ", ") + ".")
	}
	if cs := g.Children(k.ID); len(cs) > 0 {
		b.WriteString("\n\nSubtasks, step by step (a step's tasks run side by side):")
		for i, step := range g.PlanOf(cs).Steps {
			for _, c := range step {
				fmt.Fprintf(&b, "\n%d. #%d %s · %s · %s", i+1, c.Num, c.Title, c.Status, t.authorName(c.BotID))
			}
		}
	}
	return b.String()
}

// treeOrder puts each subtask right under its parent when both are listed,
// keeping the list's order otherwise.
func treeOrder(ks []store.Task) []store.Task {
	here := map[string]bool{}
	for _, k := range ks {
		here[k.ID] = true
	}
	var out []store.Task
	var add func(store.Task)
	add = func(k store.Task) {
		out = append(out, k)
		for i := len(ks) - 1; i >= 0; i-- { // the list is newest first: subtasks oldest first
			if c := ks[i]; c.Parent == k.ID && c.ID != k.ID {
				add(c)
			}
		}
	}
	for _, k := range ks {
		if k.Parent == "" || !here[k.Parent] {
			add(k)
		}
	}
	return out
}

// depthIn is how many of a task's parents are in the list.
func depthIn(ks []store.Task, k store.Task) int {
	byID := map[string]store.Task{}
	for _, x := range ks {
		byID[x.ID] = x
	}
	n := 0
	for p, ok := byID[k.Parent]; ok && n < 10; p, ok = byID[p.Parent] {
		n++
	}
	return n
}
