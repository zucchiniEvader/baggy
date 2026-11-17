package team

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/tool"
)

// EventTask: a task changed (its status, a run, its timeline); ChatID is
// the chat it came from, BotID its executor.
const EventTask EventKind = "task"

// DefaultTaskSlots is how many task runs work at once when TaskSlots is
// unset.
const DefaultTaskSlots = 2

// TaskTimeout is how long one run of a task may work.
var TaskTimeout = time.Hour

// maxRestartResumes is how many runs in a row a restart may cut off before
// the task fails rather than carries on by itself again.
const maxRestartResumes = 2

// Why a run's context ends, besides its timeout.
var (
	errTaskStopped = errors.New("stopped")
	errTaskClosed  = errors.New("closed") // done or cancelled while it ran: the status is set already
	errTaskQuit    = errors.New("quit")   // the app is stopping: the run is left for the next start
)

// taskLive is a run at work.
type taskLive struct {
	task     string
	run      store.TaskRun
	cancel   context.CancelCauseFunc
	steering *agent.Queue
	done     chan struct{}
	stopper  string // who stopped it

	mu      sync.Mutex
	steps   []string
	text    string
	started time.Time
	finish  *taskFinish
}

type taskFinish struct{ outcome, summary string }

// TaskLive is a run at work as a UI shows it.
type TaskLive struct {
	Run     string        `json:"run"`
	Steps   []string      `json:"steps"` // its last tool calls
	Text    string        `json:"text"`  // what it said last
	Took    time.Duration `json:"took"`
	StepsIn int           `json:"steps_in"` // how many calls in all
}

func (t *Team) taskSlots() int {
	if t.TaskSlots != nil {
		if n := t.TaskSlots(); n > 0 {
			return n
		}
	}
	return DefaultTaskSlots
}

func (t *Team) emitTask(k store.Task) {
	t.emit(Event{Kind: EventTask, ChatID: k.ChatID, BotID: k.BotID})
}

// StartTasks picks up the tasks a restart left, then runs the queue: runs
// queued before it wait for it. A run the app stopped in the middle of
// carries on in its session, unless restarts cut off the last runs already.
func (t *Team) StartTasks() {
	runs, _ := t.Store.RunsIn(store.RunRunning)
	for _, r := range runs {
		r.Status, r.Reason, r.Ended = store.RunFailed, "restart", ms(t.now())
		t.Store.UpdateTaskRun(r)
		k, err := t.Store.Task(r.TaskID)
		if err != nil {
			continue
		}
		t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, "The app stopped while this run worked.")
		if t.restartsInARow(k.ID) > maxRestartResumes {
			t.setStatus(k, store.TaskFailed)
			t.report(k, fmt.Sprintf("[Task #%d %q failed: the app stopped while it worked, %d times in a row.]", k.Num, k.Title, maxRestartResumes+1))
			continue
		}
		if _, err := t.Store.AddTaskRun(k.ID, r.ID); err == nil {
			t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, "It carries on where it was cut off.")
			t.setStatus(k, store.TaskQueued)
		}
	}
	// A task left running with no run at work (a crash between writes).
	if ks, err := t.Store.Tasks(store.TaskFilter{Open: true}); err == nil {
		for _, k := range ks {
			if k.Status == store.TaskRunning && t.queuedRun(k.ID) == nil && !t.hasSubtasks(k.ID) {
				t.setStatus(k, store.TaskFailed)
			}
		}
	}
	t.taskMu.Lock()
	t.tasksOn = true
	t.taskMu.Unlock()
	t.pumpTasks()
}

// restartsInARow is how many of a task's newest runs a restart cut off.
func (t *Team) restartsInARow(taskID string) int {
	runs, _ := t.Store.TaskRuns(taskID)
	n := 0
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Status == store.RunQueued {
			continue
		}
		if runs[i].Reason != "restart" {
			break
		}
		n++
	}
	return n
}

// StopTasks stops every run at work for quitting: each is left as running,
// so the next StartTasks carries it on. It waits a few seconds for them.
func (t *Team) StopTasks() {
	t.taskMu.Lock()
	t.tasksOn = false
	var ls []*taskLive
	for _, l := range t.live {
		ls = append(ls, l)
		l.cancel(errTaskQuit)
	}
	t.taskMu.Unlock()
	deadline := time.After(5 * time.Second)
	for _, l := range ls {
		select {
		case <-l.done:
		case <-deadline:
			return
		}
	}
}

// pumpTasks starts queued runs, oldest first, while slots are free; a task
// runs one run at a time. The start of a task's work (a first run, a
// rerun) waits for what the task waits for (graph.go); a task with subtasks
// does not run at all.
func (t *Team) pumpTasks() {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	if !t.tasksOn {
		return
	}
	queued, err := t.Store.RunsIn(store.RunQueued)
	if err != nil || len(queued) == 0 {
		return
	}
	g, err := LoadGraph(t.Store)
	if err != nil {
		return
	}
	for _, r := range queued {
		if len(t.live) >= t.taskSlots() {
			return
		}
		if t.live[r.TaskID] != nil {
			continue
		}
		if g.HasChildren(r.TaskID) {
			r.Status, r.Reason, r.Ended = store.RunStopped, "it has subtasks, which do the work", ms(t.now())
			t.Store.UpdateTaskRun(r)
			continue
		}
		if r.Continues == "" && !g.Gate(r.TaskID).Open() {
			continue
		}
		t.startRunLocked(r)
	}
}

func (t *Team) hasSubtasks(id string) bool {
	ks, _ := t.Store.Tasks(store.TaskFilter{Parent: id})
	return len(ks) > 0
}

func (t *Team) queuedRun(taskID string) *store.TaskRun {
	runs, _ := t.Store.TaskRuns(taskID)
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Status == store.RunQueued {
			return &runs[i]
		}
	}
	return nil
}

// lastRun is a task's newest run that has started, nil if none.
func (t *Team) lastRun(taskID string) *store.TaskRun {
	runs, _ := t.Store.TaskRuns(taskID)
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].Status != store.RunQueued {
			return &runs[i]
		}
	}
	return nil
}

// Waiting says why a task's queued run has not started: another task holds
// every slot. "" when it is not queued.
func (t *Team) TaskWaiting(taskID string) string {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	r := t.queuedRun(taskID)
	if r == nil {
		return ""
	}
	if !t.tasksOn {
		return "tasks are not running here"
	}
	if r.Continues == "" {
		if g, err := LoadGraph(t.Store); err == nil {
			if why := g.Gate(taskID).Why(); why != "" {
				return why
			}
		}
	}
	if len(t.live) >= t.taskSlots() {
		return fmt.Sprintf("waiting for a slot: %d task(s) at work", len(t.live))
	}
	return ""
}

func (t *Team) startRunLocked(r store.TaskRun) {
	k, err := t.Store.Task(r.TaskID)
	if err != nil {
		r.Status, r.Reason, r.Ended = store.RunFailed, err.Error(), ms(t.now())
		t.Store.UpdateTaskRun(r)
		return
	}
	base, cancel := context.WithCancelCause(context.Background())
	ctx, stopTimer := context.WithTimeout(base, TaskTimeout)
	l := &taskLive{task: k.ID, run: r, cancel: cancel, steering: agent.NewQueue(agent.QueueAll), done: make(chan struct{}), started: t.now()}
	if t.live == nil {
		t.live = map[string]*taskLive{}
	}
	t.live[k.ID] = l
	r.Status, r.Started = store.RunRunning, ms(l.started)
	t.Store.UpdateTaskRun(r)
	l.run = r
	t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, "A run started.")
	k = t.setStatus(k, store.TaskRunning)
	t.active.Add(1)
	go func() {
		defer func() {
			stopTimer()
			cancel(nil)
			t.taskMu.Lock()
			delete(t.live, k.ID)
			t.taskMu.Unlock()
			close(l.done)
			t.active.Done()
			t.pumpTasks()
		}()
		t.execute(ctx, l, k)
	}()
}

// setStatus writes a task's status and tells the UI; its parents take
// their status from it again.
func (t *Team) setStatus(k store.Task, status string) store.Task {
	changed := k.Status != status
	if changed {
		k.Status = status
		if saved, err := t.Store.UpdateTask(k); err == nil {
			k = saved
		}
	}
	t.emitTask(k)
	if changed {
		t.statusChanged(k)
	}
	return k
}

// statusChanged is what a task's new status does to the graph: its parents
// derive theirs again, and a cancelled task tells those that wait for it.
func (t *Team) statusChanged(k store.Task) {
	if k.Status == store.TaskCancelled {
		if g, err := LoadGraph(t.Store); err == nil {
			for _, d := range g.Dependents(k.ID) {
				if w, ok := g.Task(d.TaskID); ok && !store.Closed(w.Status) {
					t.Store.AddTaskEvent(w.ID, store.System, store.EventStatus, fmt.Sprintf("#%d, which this task waits for, was cancelled: it does not start by itself. Remove that dependency, or cancel this task.", k.Num))
					t.emitTask(w)
				}
			}
		}
	}
	t.derive(k.Parent)
}

// derive gives a parent, and its parents up, the status its subtasks make.
// A parent cancelled stays so. The highest one that came to review this way
// reports, with every subtask's report: a stage is ready.
func (t *Team) derive(parentID string) {
	if parentID == "" {
		return
	}
	t.deriveMu.Lock()
	defer t.deriveMu.Unlock()
	var ready *store.Task
	var g *Graph
	for seen := map[string]bool{}; parentID != "" && !seen[parentID]; {
		seen[parentID] = true
		var err error
		if g, err = LoadGraph(t.Store); err != nil {
			return
		}
		p, ok := g.Task(parentID)
		if !ok || p.Status == store.TaskCancelled {
			break
		}
		st, ok := g.Derive(parentID)
		if !ok || st == p.Status {
			break
		}
		p.Status = st
		if p, err = t.Store.UpdateTask(p); err != nil {
			return
		}
		t.Store.AddTaskEvent(p.ID, store.System, store.EventStatus, "Its subtasks make it "+st+".")
		t.emitTask(p)
		if st == store.TaskReview {
			p := p
			ready = &p
		}
		parentID = p.Parent
	}
	if ready != nil {
		if g, _ = LoadGraph(t.Store); g != nil {
			t.report(*ready, t.stageReport(g, *ready))
		}
	}
}

// stageReport is what the chat reads when every subtask of a task is ready:
// each one's report.
func (t *Team) stageReport(g *Graph, p store.Task) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Task #%d %q (%s): every subtask is ready for review.]\n", p.Num, p.Title, p.ID)
	for _, l := range g.Leaves(p.ID) {
		if l.Status == store.TaskCancelled {
			continue
		}
		fmt.Fprintf(&b, "\n- #%d %s (%s, %s)", l.Num, l.Title, t.authorName(l.BotID), l.Status)
		if l.Summary != "" {
			b.WriteString(": " + oneLine(l.Summary, 600))
		}
		if l.Branch != "" {
			b.WriteString(" [branch " + l.Branch + "]")
		}
	}
	fmt.Fprintf(&b, "\n\nCheck what matters before you tell the user. Accepting #%d accepts every subtask in review; a comment on a subtask sends that one back.", p.Num)
	return b.String()
}

// originChat is where a task's reports go and its approvals wait: the chat
// it came from, else its executor's DM.
func (t *Team) originChat(k store.Task) (store.Chat, error) {
	if c, err := t.Store.Chat(k.ChatID); err == nil {
		return c, nil
	}
	return t.Store.DMOf(k.BotID)
}

// execute runs one run of a task in its session.
func (t *Team) execute(ctx context.Context, l *taskLive, k store.Task) {
	end := func(status, reason string) {
		l.mu.Lock()
		steps := len(l.steps)
		l.mu.Unlock()
		r := l.run
		r.Status, r.Reason, r.Ended, r.Steps = status, reason, ms(t.now()), steps
		t.Store.UpdateTaskRun(r)
	}
	role, err := t.Store.Bot(k.BotID)
	if err != nil {
		end(store.RunFailed, "its bot is gone")
		t.failTask(k, "its bot is gone", "")
		return
	}
	if t.coordinates(role) {
		why := role.Name + " coordinates and does not do tasks"
		end(store.RunFailed, why)
		t.failTask(k, why, "")
		return
	}
	chat, err := t.originChat(k)
	if err != nil {
		end(store.RunFailed, err.Error())
		t.failTask(k, err.Error(), "")
		return
	}
	model, err := t.Model(role)
	if err != nil {
		end(store.RunFailed, err.Error())
		t.failTask(k, err.Error(), "")
		return
	}
	if k.Branch != "" && !isGitRepo(k.Dir) {
		base, note := t.worktreeBase(k)
		if err := makeWorktree(k.Repo, k.Dir, k.Branch, base); err != nil {
			why := "making its worktree: " + err.Error()
			end(store.RunFailed, why)
			t.failTask(k, why, "")
			return
		}
		if note != "" {
			t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, note)
		}
	}
	if info, err := os.Stat(k.Dir); err != nil || !info.IsDir() {
		end(store.RunFailed, "no folder "+k.Dir)
		t.failTask(k, "its folder "+k.Dir+" is not there", "")
		return
	}
	msgs, err := t.Store.TaskMessages(k.ID)
	if err != nil {
		end(store.RunFailed, err.Error())
		t.failTask(k, err.Error(), "")
		return
	}
	prompt := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: t.runPrompt(k, l.run, len(msgs) == 0)}}}
	t.Store.AppendTaskMessages(k.ID, prompt)
	msgs = append(msgs, prompt)

	var tools []tool.Tool
	if t.Tools != nil {
		tools = t.Tools(role, k.Dir)
	}
	tools = append(tools, t.workerTaskTools(l, k, role, chat)...)
	system := taskSystem(role, k, t.creatorName(k), t.now(), has(tools, "claude_code"))
	hooks := agent.Hooks{}
	if t.Approve != nil {
		hooks.BeforeToolCall = func(call agent.Part) *tool.Result { return t.Approve(ctx, role, chat, call) }
	}
	opts := agent.Options{
		System:   system,
		Tools:    tools,
		Hooks:    hooks,
		Retry:    t.Retry,
		Steering: l.steering,
		Compact:  t.taskCompactor(k.ID, model, modelID(model, role), system, tools),
		Emit: func(e agent.Event) {
			switch e.Kind {
			case agent.EventToolStart:
				l.mu.Lock()
				l.steps = append(l.steps, e.Call.Name+" "+oneLine(argsLine(e.Call.Args), 100))
				l.mu.Unlock()
				t.emitTask(k)
			case agent.EventMessageEnd:
				t.Store.AppendTaskMessages(k.ID, *e.Message)
				if e.Message.Role == agent.RoleAssistant {
					if s := strings.TrimSpace(textOf(*e.Message)); s != "" {
						l.mu.Lock()
						l.text = s
						l.mu.Unlock()
					}
				}
			}
		},
	}
	out := agent.Run(ctx, model, msgs, opts)
	if l.finished() == nil && ctx.Err() == nil && !failed(out) {
		// Once more, told to report: a run ends with finish_task.
		nudge := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: nudgeText}}}
		t.Store.AppendTaskMessages(k.ID, nudge)
		t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, "It stopped without finish_task and was reminded.")
		msgs = append(append(msgs, out...), nudge)
		out = agent.Run(ctx, model, msgs, opts)
	}
	last := ""
	for i := len(out) - 1; i >= 0 && last == ""; i-- {
		if out[i].Role == agent.RoleAssistant {
			last = strings.TrimSpace(textOf(out[i]))
		}
	}
	k, _ = t.Store.Task(k.ID) // as it stands now: a comment or the session may have changed it
	cause := context.Cause(ctx)
	switch f := l.finished(); {
	case f != nil:
		end(store.RunDone, "")
		k.Summary = f.summary
		status, head := store.TaskReview, "ready for review"
		if f.outcome == "blocked" {
			status, head = store.TaskBlocked, "blocked: "+role.Name+" needs you"
		}
		k.Status = status
		k, _ = t.Store.UpdateTask(k)
		t.Store.AddTaskEvent(k.ID, role.ID, store.EventReport, f.summary)
		t.emitTask(k)
		if k.Parent == "" || status != store.TaskReview { // a subtask ready waits for its stage to report
			t.report(k, taskReport(k, role, head, f.summary))
		}
		t.statusChanged(k)
	case errors.Is(cause, errTaskQuit):
		// left as running: the next start carries it on
	case errors.Is(cause, errTaskClosed):
		end(store.RunStopped, "the task was closed")
	case errors.Is(cause, errTaskStopped):
		l.mu.Lock()
		who := l.stopper
		l.mu.Unlock()
		end(store.RunStopped, "stopped by "+who)
		t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, "Stopped by "+who+". A comment carries it on.")
		t.setStatus(k, store.TaskBlocked)
	case errors.Is(cause, context.DeadlineExceeded):
		why := fmt.Sprintf("it ran out of time (%s)", TaskTimeout)
		end(store.RunFailed, why)
		t.failTask(k, why, last)
	case failed(out):
		why := errorOf(out[len(out)-1])
		end(store.RunFailed, why)
		t.failTask(k, why, last)
	default:
		end(store.RunFailed, "it ended without finish_task")
		t.failTask(k, "it ended without finish_task", last)
	}
}

func failed(out []agent.Message) bool {
	return len(out) > 0 && out[len(out)-1].StopReason == agent.StopError
}

func (l *taskLive) finished() *taskFinish {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.finish
}

// failTask marks a task failed and tells the chat it came from.
func (t *Team) failTask(k store.Task, why, last string) {
	t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, "The run failed: "+why)
	k = t.setStatus(k, store.TaskFailed)
	text := fmt.Sprintf("[Task #%d %q failed: %s.]", k.Num, k.Title, why)
	if last != "" {
		text += "\nWhat it said last:\n\n" + clipReport(last)
	}
	text += "\nA comment on the task carries it on in its session; a rerun starts over."
	t.report(k, text)
}

// report delivers a note about a task into the chat it came from, which
// wakes the bot there (in a group, its creator first, else its executor).
func (t *Team) report(k store.Task, text string) {
	chat, err := t.originChat(k)
	if err != nil {
		return
	}
	meta := store.Meta{}
	if chat.Kind == store.Group {
		for _, who := range []string{k.AssignedBy, k.CreatedBy, k.BotID} {
			if who != "" && contains(chat.Members, who) {
				meta.Mentions = []string{who}
				break
			}
		}
	}
	msg := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: text}}}
	t.deliver(chat.ID, store.System, meta, msg)
}

// taskReport is what the chat reads when the executor finishes a run: a
// first line that stands alone, then its summary and where the work is.
func taskReport(k store.Task, role store.Bot, head, summary string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[Task #%d %q (%s): %s.]\n\n%s", k.Num, k.Title, k.ID, head, clipReport(summary))
	if k.Branch != "" {
		fmt.Fprintf(&b, "\n\nThe work is in %s, on branch %s of %s; nothing is merged.", k.Dir, k.Branch, k.Repo)
	}
	if k.Status == store.TaskReview {
		b.WriteString("\n\nCheck what matters before you tell the user it is done. They accept it on the task, or comment to have it changed; a comment of yours (tasks comment) sends it back too.")
	} else {
		b.WriteString("\n\nAsk the user what it needs, then answer on the task with tasks comment: that carries it on.")
	}
	return b.String()
}

func (t *Team) creatorName(k store.Task) string {
	if k.CreatedBy == store.User {
		return "the user"
	}
	if k.CreatedBy == k.BotID {
		return ""
	}
	if b, err := t.Store.Bot(k.CreatedBy); err == nil {
		return b.Name
	}
	return "a teammate"
}

// runPrompt is the message a run starts with: the task itself the first
// time, else what happened since the last run; with the comments written
// since, either way.
func (t *Team) runPrompt(k store.Task, r store.TaskRun, first bool) string {
	var b strings.Builder
	prev := t.runBefore(k.ID, r.ID)
	var since int64
	switch {
	case first:
		fmt.Fprintf(&b, "Task #%d: %s\n\n%s", k.Num, k.Title, k.Brief)
		b.WriteString(t.taskContext(k))
		since = 0
		if prev != nil { // a rerun: comments from before it were for the old session
			since = prev.Ended
		}
	case prev != nil && prev.Reason == "restart":
		b.WriteString("[The app restarted while you worked on this task, which cut the run off. What you did is above; a file may be half-written or a command half-done. Check where things stand, then carry on.]")
		since = prev.Ended
	case prev != nil && prev.Status == store.RunStopped:
		b.WriteString("[Your last run was stopped. The task carries on now.]")
		since = prev.Ended
	default:
		fmt.Fprintf(&b, "[Task #%d carries on in this session.]", k.Num)
		if prev != nil {
			since = prev.Ended
		}
	}
	evs, _ := t.Store.TaskEvents(k.ID, 0)
	var lines []string
	for _, e := range evs {
		if e.Kind == store.EventComment && e.Created >= since {
			lines = append(lines, fmt.Sprintf("- %s (%s): %s", t.authorName(e.Author), fromMS(e.Created).Format("Jan 2 15:04"), e.Text))
		}
	}
	switch {
	case len(lines) > 0 && first:
		b.WriteString("\n\nComments on the task:\n" + strings.Join(lines, "\n"))
	case len(lines) > 0:
		b.WriteString("\n\nComments on the task since then:\n" + strings.Join(lines, "\n"))
	case !first && (prev == nil || prev.Reason != "restart"):
		b.WriteString("\n\nNo new comments: look at where the work stands and finish it.")
	}
	if !first {
		b.WriteString("\n\nEnd with finish_task again.")
	}
	return b.String()
}

// runBefore is the run that ended before r.
func (t *Team) runBefore(taskID, runID string) *store.TaskRun {
	runs, _ := t.Store.TaskRuns(taskID)
	var prev *store.TaskRun
	for i := range runs {
		if runs[i].ID == runID {
			return prev
		}
		if runs[i].Status != store.RunQueued {
			prev = &runs[i]
		}
	}
	return prev
}

func (t *Team) authorName(id string) string {
	switch id {
	case store.User:
		return "the user"
	case store.System:
		return "Baggy"
	}
	if b, err := t.Store.Bot(id); err == nil {
		return b.Name
	}
	return id
}

const nudgeText = "[You stopped without calling finish_task, so nobody has heard from you. Call finish_task now: outcome done with your summary if the work is ready, or blocked with what you need from the user.]"

func taskSystem(role store.Bot, k store.Task, creator string, now time.Time, claude bool) string {
	var s strings.Builder
	fmt.Fprintf(&s, "You are %s (id %s), working on task #%d, %q", role.Name, role.ID, k.Num, k.Title)
	if creator != "" {
		fmt.Fprintf(&s, ", which %s handed you", creator)
	}
	fmt.Fprintf(&s, ". You work on it on your own, outside any chat: nobody reads what you write here until you report with finish_task. Your tools run in %s. Today is %s.\n\n", k.Dir, now.Format("Monday, 2 January 2006"))
	if d := strings.TrimSpace(role.Description); d != "" {
		s.WriteString("## Who you are\n\n" + d + "\n\n")
	}
	s.WriteString("## How to work\n\n" +
		"- No one is there to answer questions while you work: decide what is reasonable and say what you assumed. When you truly cannot go on without the user (a decision only they can make, access you lack), stop and report blocked.\n" +
		"- Stay inside the task. Check your work (build, tests, reading it back) before you call it done.\n" +
		"- Comments on the task reach you as messages, while you work or in a later run of this same session: follow them.\n" +
		"- task_note puts a short line on the task's timeline for the user (a decision, a finding worth keeping); use it sparingly.\n" +
		"- End every run with finish_task: outcome done with a summary (what you did, where: files, branch, links; how you checked it; what is left), or blocked with exactly what you need. It is the only thing that reaches anyone.\n")
	if k.Branch != "" {
		fmt.Fprintf(&s, "- You work in a git worktree of %s made for this task, on branch %s. Commit your work there. Do not merge it into another branch, push, or touch %s itself unless the task says so.\n", k.Repo, k.Branch, k.Repo)
	}
	if claude {
		s.WriteString("\n## Claude Code\n\nCode changes are Claude Code's: hand them to it with claude_code, which waits until it is done and gives you its report. Write each request in full. Then check its work yourself (the diff, the build, the tests) and send it back with claude_code when something is wrong, before you finish.")
	}
	return s.String()
}

// taskCompactor summarizes the older part of a task's session when it
// outgrows its share of the window, as a chat's compaction does, and keeps
// the result as the session.
func (t *Team) taskCompactor(taskID string, model agent.Model, modelID, system string, tools []tool.Tool) func(context.Context, []agent.Message, bool) ([]agent.Message, bool) {
	c := t.Compaction
	if c == nil {
		return nil
	}
	return func(ctx context.Context, msgs []agent.Message, force bool) ([]agent.Message, bool) {
		window := c.window(modelID)
		fixed := agent.TextTokens(system)
		for _, tl := range tools {
			fixed += agent.TextTokens(tl.Description()) + agent.TextTokens(string(tl.Schema()))
		}
		if !force && fixed+agent.EstimateTokens(msgs) < int(c.limit(0)*float64(window)) {
			return nil, false
		}
		k := cutPoint(msgs, int(or(c.Keep, 0.25)*float64(window)))
		if k <= 0 {
			return nil, false
		}
		summary, err := summarize(ctx, model, msgs[:k], window)
		if err != nil {
			return nil, false
		}
		m := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Kind: KindCompaction,
			Parts: []agent.Part{{Kind: agent.PartText, Text: "[Summary of your work on this task before this point]\n\n" + summary}}}
		out := append([]agent.Message{m}, withoutThinking(msgs[k:])...)
		t.Store.SetTaskMessages(taskID, out)
		return out, true
	}
}

// IsCoordinator is the default rule for a bot that coordinates: one made
// from Chef's template. A coordinator never takes on a task nor creates
// one: it assigns work to a teammate (tasks assign), who creates its own,
// and it checks, comments on, accepts and stops tasks.
func IsCoordinator(b store.Bot) bool { return b.Template == "chef" }

func (t *Team) coordinates(b store.Bot) bool {
	if t.Coordinator != nil {
		return t.Coordinator(b)
	}
	return IsCoordinator(b)
}

// ---- what the UI and the tools do to tasks ----

// TaskSpec is a new task.
type TaskSpec struct {
	Title, Brief string
	Bot          string // the executor's id; the creator when "" and it is a bot
	CreatedBy    string // a bot id, or store.User
	Chat         string // the chat it comes from
	Folder       string // where it works; the executor's working folder when ""
	Worktree     bool   // in a git worktree of Folder, on a branch of its own
	// ClaudeCode: nil follows the executor's Claude Code switch.
	ClaudeCode *bool
	Start      bool // queue its first run now; else it waits in the backlog
	// Assignment is the coordinator's assignment the task takes on: only
	// the bot it was given to creates it, and does it itself; its reports
	// go to the chat the coordinator assigned it from.
	Assignment string
	// Parent is the task it is a subtask of (id or #number): it reports with
	// its stage, to the parent's chat, and works in the parent's folder
	// unless Folder says otherwise.
	Parent string
	// DependsOn are the tasks it waits for before its work starts.
	DependsOn []DepSpec
}

// DepSpec is a task waited for: by id or #number; RequireDone takes done
// only, else review is enough.
type DepSpec struct {
	Task        string `json:"task"`
	RequireDone bool   `json:"require_done"`
}

// CreateTask makes a task and, with Start, queues its first run.
func (t *Team) CreateTask(s TaskSpec) (store.Task, error) {
	exec := s.Bot
	if exec == "" {
		exec = s.CreatedBy
	}
	role, err := t.Store.Bot(exec)
	if err != nil {
		return store.Task{}, fmt.Errorf("no bot %s to do it", exec)
	}
	if t.coordinates(role) {
		return store.Task{}, fmt.Errorf("%s coordinates and does not take on tasks: give the work to a teammate", role.Name)
	}
	if by, err := t.Store.Bot(s.CreatedBy); err == nil && t.coordinates(by) {
		return store.Task{}, fmt.Errorf("%s coordinates and does not create tasks: assign the work to a teammate with tasks assign, who creates its own", by.Name)
	}
	chatID, assignedBy := s.Chat, ""
	var parent *store.Task
	if strings.TrimSpace(s.Parent) != "" {
		p, err := t.findTask(s.Parent)
		if err != nil {
			return store.Task{}, err
		}
		if err := t.mayHaveSubtasks(p); err != nil {
			return store.Task{}, err
		}
		parent, chatID, assignedBy = &p, p.ChatID, p.AssignedBy
	}
	if s.Assignment != "" {
		as, err := t.Store.Assignment(s.Assignment)
		if err != nil {
			return store.Task{}, fmt.Errorf("no assignment %s", s.Assignment)
		}
		if as.To != s.CreatedBy || role.ID != s.CreatedBy {
			return store.Task{}, errors.New("an assignment is taken on by the bot it was given to, who does the task itself")
		}
		if k, err := t.Store.TaskFor(as.ID); err == nil {
			return store.Task{}, fmt.Errorf("assignment %s is taken on already, as task #%d: comment on that one instead", as.ID, k.Num)
		}
		chatID, assignedBy = as.Chat, as.By
	}
	dir := t.Store.WorkDir(role)
	if ch, err := t.Store.Chat(chatID); err == nil && ch.Kind == store.Group && strings.TrimSpace(ch.Folder) != "" {
		dir = t.Store.ChatDir(role, ch) // the group's project
	}
	if parent != nil && parent.Dir != "" {
		dir = parent.Dir
		if parent.Repo != "" {
			dir = parent.Repo // a worktree of the stage's checkout, not the stage's own
		}
	}
	if f := strings.TrimSpace(s.Folder); f != "" {
		dir = expandHome(f)
		if !filepath.IsAbs(dir) {
			return store.Task{}, fmt.Errorf("the folder %q is not a full path", f)
		}
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return store.Task{}, fmt.Errorf("there is no folder %s", dir)
	}
	cc := role.ClaudeCode && t.ClaudeCode != nil
	if s.ClaudeCode != nil {
		if *s.ClaudeCode && t.ClaudeCode == nil {
			return store.Task{}, errors.New("Claude Code is not set up here")
		}
		cc = *s.ClaudeCode
	}
	if s.Worktree && !isGitRepo(dir) {
		return store.Task{}, fmt.Errorf("%s is not a git checkout, so the task cannot have a worktree: leave worktree off", dir)
	}
	// What it waits for, checked against the graph with it in it.
	g, err := LoadGraph(t.Store)
	if err != nil {
		return store.Task{}, err
	}
	draft := store.Task{ID: "new", Title: strings.TrimSpace(s.Title), Status: store.TaskBacklog}
	if parent != nil {
		draft.Parent = parent.ID
	}
	var deps []store.TaskDep
	for _, d := range s.DependsOn {
		on, err := t.findTask(d.Task)
		if err != nil {
			return store.Task{}, err
		}
		if err := g.with(draft, deps...).CheckDep(draft.ID, on.ID); err != nil {
			return store.Task{}, err
		}
		deps = append(deps, store.TaskDep{TaskID: draft.ID, DependsOn: on.ID, RequireDone: d.RequireDone})
	}
	k, err := t.Store.CreateTask(store.Task{Title: s.Title, Brief: s.Brief, Status: store.TaskBacklog, BotID: role.ID,
		CreatedBy: s.CreatedBy, ChatID: chatID, Dir: dir, ClaudeCode: cc, AssignedBy: assignedBy, Assignment: strings.TrimSpace(s.Assignment),
		Parent: draft.Parent})
	if err != nil {
		return store.Task{}, err
	}
	for _, d := range deps {
		if err := t.Store.SetTaskDep(k.ID, d.DependsOn, d.RequireDone); err != nil {
			t.Store.DeleteTask(k.ID)
			return store.Task{}, err
		}
	}
	if s.Worktree {
		// Made when its work starts, from the branch of the one task it
		// builds on when there is one (worktreeBase).
		k.Repo, k.Branch = dir, fmt.Sprintf("baggy/task-%d", k.Num)
		k.Dir = filepath.Join(t.Store.Dir(), "worktrees", "task-"+strconv.FormatInt(k.Num, 10))
		if k, err = t.Store.UpdateTask(k); err != nil {
			return store.Task{}, err
		}
	}
	t.Store.AddTaskEvent(k.ID, s.CreatedBy, store.EventStatus, "Created.")
	if parent != nil {
		t.becameParent(*parent, s.CreatedBy)
		t.Store.AddTaskEvent(parent.ID, s.CreatedBy, store.EventStatus, fmt.Sprintf("Subtask #%d %q added.", k.Num, k.Title))
		t.derive(parent.ID)
	}
	if s.Start {
		return t.queue(k, "", "")
	}
	t.emitTask(k)
	return k, nil
}

// queue adds a run of a task; continues is the run it carries on from.
func (t *Team) queue(k store.Task, continues, note string) (store.Task, error) {
	if _, err := t.Store.AddTaskRun(k.ID, continues); err != nil {
		return k, err
	}
	if note != "" {
		t.Store.AddTaskEvent(k.ID, store.System, store.EventRun, note)
	}
	k = t.setStatus(k, store.TaskQueued)
	t.pumpTasks()
	if fresh, err := t.Store.Task(k.ID); err == nil {
		k = fresh
	}
	return k, nil
}

func (t *Team) liveTask(id string) *taskLive {
	t.taskMu.Lock()
	defer t.taskMu.Unlock()
	return t.live[id]
}

// CommentTask writes on a task. While a run works, the comment reaches the
// executor at its next model call; a task that waits on someone (review,
// blocked, failed) carries on with it in its session; on one done,
// cancelled or in the backlog it is only kept. It says what happened.
func (t *Team) CommentTask(id, author, text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("empty comment")
	}
	k, err := t.Store.Task(id)
	if err != nil {
		return "", err
	}
	if _, err := t.Store.AddTaskEvent(k.ID, author, store.EventComment, text); err != nil {
		return "", err
	}
	if t.hasSubtasks(k.ID) {
		t.emitTask(k)
		return "kept on the task: it has subtasks and does not run itself, so comment on the subtask that should change", nil
	}
	if l := t.liveTask(k.ID); l != nil {
		msg := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText,
			Text: fmt.Sprintf("[Comment on the task from %s]\n%s", t.authorName(author), text)}}}
		l.steering.Push(msg)
		t.emitTask(k)
		return "delivered to the run at work", nil
	}
	switch k.Status {
	case store.TaskReview, store.TaskBlocked, store.TaskFailed:
		prev := ""
		if r := t.lastRun(k.ID); r != nil {
			prev = r.ID
		}
		if _, err := t.queue(k, prev, ""); err != nil {
			return "", err
		}
		return "the task carries on with it", nil
	case store.TaskQueued:
		t.emitTask(k)
		return "its run reads it when it starts", nil
	}
	t.emitTask(k)
	return "kept on the task (it is " + k.Status + ")", nil
}

// SetTaskStatus is the user's or a bot's move: done (accepted), cancelled,
// backlog (put aside), queued (start or carry on).
func (t *Team) SetTaskStatus(id, status, by string) (store.Task, error) {
	k, err := t.Store.Task(id)
	if err != nil {
		return k, err
	}
	defer t.pumpTasks() // what waits for it may start now
	if g, err := LoadGraph(t.Store); err == nil && g.HasChildren(k.ID) {
		return t.setParentStatus(g, k, status, by)
	}
	live := t.liveTask(k.ID)
	switch status {
	case store.TaskDone, store.TaskCancelled:
		if live != nil {
			live.cancel(errTaskClosed)
		}
		t.dropQueued(k.ID)
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, map[string]string{store.TaskDone: "Accepted.", store.TaskCancelled: "Cancelled."}[status])
		k = t.setStatus(k, status)
		if live != nil {
			<-live.done
		}
		return k, nil
	case store.TaskBacklog:
		if live != nil {
			return k, errors.New("it is at work: stop it first")
		}
		t.dropQueued(k.ID)
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, "Put in the backlog.")
		return t.setStatus(k, store.TaskBacklog), nil
	case store.TaskQueued:
		if live != nil || t.queuedRun(k.ID) != nil {
			return k, nil
		}
		prev := ""
		if r := t.lastRun(k.ID); r != nil {
			prev = r.ID
		}
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, "Started.")
		return t.queue(k, prev, "")
	}
	return k, fmt.Errorf("a task cannot be moved to %q: use done, cancelled, backlog or queued", status)
}

// dropQueued stops a task's queued runs before they start.
func (t *Team) dropQueued(taskID string) {
	runs, _ := t.Store.TaskRuns(taskID)
	for _, r := range runs {
		if r.Status == store.RunQueued {
			r.Status, r.Reason, r.Ended = store.RunStopped, "dropped before it started", ms(t.now())
			t.Store.UpdateTaskRun(r)
		}
	}
}

// StopTask stops a task's run at work, or the one queued: it waits, blocked,
// for a comment (or in the backlog when it never ran).
func (t *Team) StopTask(id, by string) error {
	k, err := t.Store.Task(id)
	if err != nil {
		return err
	}
	if g, err := LoadGraph(t.Store); err == nil && g.HasChildren(k.ID) {
		stopped := 0
		for _, l := range g.Leaves(k.ID) {
			if t.liveTask(l.ID) != nil || t.queuedRun(l.ID) != nil {
				if t.StopTask(l.ID, by) == nil {
					stopped++
				}
			}
		}
		if stopped == 0 {
			return errors.New("none of its subtasks is running")
		}
		return nil
	}
	if l := t.liveTask(k.ID); l != nil {
		l.mu.Lock()
		l.stopper = t.authorName(by)
		l.mu.Unlock()
		l.cancel(errTaskStopped)
		<-l.done
		return nil
	}
	if t.queuedRun(k.ID) == nil {
		return errors.New("it is not running")
	}
	t.dropQueued(k.ID)
	t.Store.AddTaskEvent(k.ID, by, store.EventRun, "Stopped before it started.")
	status := store.TaskBlocked
	if t.lastRun(k.ID) == nil {
		status = store.TaskBacklog
	}
	t.setStatus(k, status)
	return nil
}

// RerunTask starts a task over: a new session that remembers nothing of
// the last (a comment carries on with memory instead).
func (t *Team) RerunTask(id, by string) (store.Task, error) {
	k, err := t.Store.Task(id)
	if err != nil {
		return k, err
	}
	if t.liveTask(k.ID) != nil {
		return k, errors.New("it is at work: stop it first")
	}
	if t.hasSubtasks(k.ID) {
		return k, errors.New("it has subtasks and does not run itself: rerun the subtask that should start over")
	}
	t.dropQueued(k.ID)
	if err := t.Store.SetTaskMessages(k.ID, nil); err != nil {
		return k, err
	}
	k.Session, k.Summary = "", ""
	if k, err = t.Store.UpdateTask(k); err != nil {
		return k, err
	}
	t.Store.AddTaskEvent(k.ID, by, store.EventStatus, "Started over in a new session.")
	return t.queue(k, "", "")
}

// DeleteTask removes a task that is not at work. Its worktree stays.
func (t *Team) DeleteTask(id string) error {
	k, err := t.Store.Task(id)
	if err != nil {
		return err
	}
	if t.liveTask(k.ID) != nil {
		return errors.New("it is at work: stop it first")
	}
	if err := t.Store.DeleteTask(k.ID); err != nil {
		return err
	}
	t.emitTask(k)
	t.derive(k.Parent)
	t.pumpTasks() // what waited for it waits no more
	return nil
}

// TaskLive is a task's run at work, if one is.
func (t *Team) TaskLive(id string) (TaskLive, bool) {
	l := t.liveTask(id)
	if l == nil {
		return TaskLive{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return TaskLive{Run: l.run.ID, Steps: append([]string(nil), l.steps[max(0, len(l.steps)-12):]...), Text: l.text,
		Took: t.now().Sub(l.started), StepsIn: len(l.steps)}, true
}

// findTask resolves a task by id, "#12" or "12".
func (t *Team) findTask(ref string) (store.Task, error) {
	ref = strings.TrimSpace(ref)
	if k, err := t.Store.Task(ref); err == nil {
		return k, nil
	}
	if n, err := strconv.ParseInt(strings.TrimPrefix(ref, "#"), 10, 64); err == nil {
		if k, err := t.Store.TaskByNum(n); err == nil {
			return k, nil
		}
	}
	return store.Task{}, fmt.Errorf("no task %q", ref)
}

// ---- worktrees ----

func expandHome(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if p == "~" {
			return home
		}
		if rest, ok := strings.CutPrefix(p, "~/"); ok {
			return filepath.Join(home, rest)
		}
	}
	return p
}

func isGitRepo(dir string) bool {
	out, err := exec.Command("git", "-C", dir, "rev-parse", "--is-inside-work-tree").Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// makeWorktree checks out branch (made from base when new) of repo at path;
// one there from before is kept.
func makeWorktree(repo, path, branch, base string) error {
	if isGitRepo(path) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	args := []string{"-C", repo, "worktree", "add", "-b", branch, path, base}
	if exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch).Run() == nil {
		args = []string{"-C", repo, "worktree", "add", path, branch}
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---- the graph: what the UI and the tools change ----

// mayHaveSubtasks refuses a parent that cannot take a subtask: one
// cancelled, or one at work itself.
func (t *Team) mayHaveSubtasks(p store.Task) error {
	if p.Status == store.TaskCancelled {
		return fmt.Errorf("#%d is cancelled and takes no subtasks", p.Num)
	}
	if t.liveTask(p.ID) != nil {
		return fmt.Errorf("#%d is at work itself, so it cannot take subtasks: stop it first, or make a stage's task with start: false before its subtasks", p.Num)
	}
	return nil
}

// becameParent drops a task's queued runs once it has subtasks: they do the
// work now.
func (t *Team) becameParent(p store.Task, by string) {
	if t.queuedRun(p.ID) != nil {
		t.dropQueued(p.ID)
		t.Store.AddTaskEvent(p.ID, by, store.EventRun, "It has subtasks now, which do the work: its own run is dropped.")
	}
}

// setParentStatus is a move on a task with subtasks, which takes its status
// from them: accepting it accepts every subtask in review, cancelling it
// cancels them all, starting it starts those in the backlog.
func (t *Team) setParentStatus(g *Graph, k store.Task, status, by string) (store.Task, error) {
	leaves := g.Leaves(k.ID)
	switch status {
	case store.TaskDone:
		if k.Status != store.TaskReview && k.Status != store.TaskDone {
			var open []string
			for _, l := range leaves {
				if l.Status != store.TaskReview && !store.Closed(l.Status) {
					open = append(open, fmt.Sprintf("#%d (%s)", l.Num, l.Status))
				}
			}
			return k, fmt.Errorf("not every subtask is ready: %s", strings.Join(open, ", "))
		}
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, "Accepted, with every subtask.")
		for _, l := range leaves {
			if l.Status == store.TaskReview {
				t.SetTaskStatus(l.ID, store.TaskDone, by)
			}
		}
	case store.TaskCancelled:
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, "Cancelled, with every subtask.")
		t.setStatus(k, store.TaskCancelled)
		for _, d := range g.Descendants(k.ID) {
			if g.HasChildren(d.ID) && !store.Closed(d.Status) {
				t.setStatus(d, store.TaskCancelled)
			}
		}
		for _, l := range leaves {
			if !store.Closed(l.Status) {
				t.SetTaskStatus(l.ID, store.TaskCancelled, by)
			}
		}
	case store.TaskQueued:
		started := 0
		for _, l := range leaves {
			if l.Status == store.TaskBacklog {
				if _, err := t.SetTaskStatus(l.ID, store.TaskQueued, by); err == nil {
					started++
				}
			}
		}
		if started == 0 {
			return k, errors.New("none of its subtasks waits in the backlog")
		}
	default:
		return k, fmt.Errorf("#%d takes its status from its subtasks: move those instead", k.Num)
	}
	fresh, err := t.Store.Task(k.ID)
	if err != nil {
		return k, nil
	}
	return fresh, nil
}

// SetTaskParent makes a task a subtask of another (by id or #number), or of
// none with "".
func (t *Team) SetTaskParent(id, parentRef, by string) (store.Task, error) {
	k, err := t.findTask(id)
	if err != nil {
		return k, err
	}
	old := k.Parent
	if strings.TrimSpace(parentRef) == "" {
		if old == "" {
			return k, nil
		}
		k.Parent = ""
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, "No longer a subtask.")
	} else {
		p, err := t.findTask(parentRef)
		if err != nil {
			return k, err
		}
		g, err := LoadGraph(t.Store)
		if err != nil {
			return k, err
		}
		if err := g.CheckParent(k.ID, p.ID); err != nil {
			return k, err
		}
		if err := t.mayHaveSubtasks(p); err != nil {
			return k, err
		}
		t.becameParent(p, by)
		k.Parent = p.ID
		t.Store.AddTaskEvent(k.ID, by, store.EventStatus, fmt.Sprintf("A subtask of #%d now.", p.Num))
		t.Store.AddTaskEvent(p.ID, by, store.EventStatus, fmt.Sprintf("Subtask #%d %q added.", k.Num, k.Title))
	}
	if k, err = t.Store.UpdateTask(k); err != nil {
		return k, err
	}
	t.emitTask(k)
	t.derive(old)
	t.derive(k.Parent)
	t.pumpTasks()
	return t.Store.Task(k.ID)
}

// AddTaskDep has a task wait for another, or changes requireDone of an
// edge that is there.
func (t *Team) AddTaskDep(id, onRef string, requireDone bool, by string) error {
	k, err := t.findTask(id)
	if err != nil {
		return err
	}
	on, err := t.findTask(onRef)
	if err != nil {
		return err
	}
	g, err := LoadGraph(t.Store)
	if err != nil {
		return err
	}
	if err := g.CheckDep(k.ID, on.ID); err != nil {
		return err
	}
	if err := t.Store.SetTaskDep(k.ID, on.ID, requireDone); err != nil {
		return err
	}
	text := fmt.Sprintf("Waits for #%d now.", on.Num)
	if requireDone {
		text = fmt.Sprintf("Waits for #%d to be done now.", on.Num)
	}
	t.Store.AddTaskEvent(k.ID, by, store.EventStatus, text)
	t.emitTask(k)
	return nil
}

// RemoveTaskDep has a task wait for another no more.
func (t *Team) RemoveTaskDep(id, onRef, by string) error {
	k, err := t.findTask(id)
	if err != nil {
		return err
	}
	on, err := t.findTask(onRef)
	if err != nil {
		return err
	}
	if err := t.Store.RemoveTaskDep(k.ID, on.ID); err != nil {
		return fmt.Errorf("#%d does not wait for #%d", k.Num, on.Num)
	}
	t.Store.AddTaskEvent(k.ID, by, store.EventStatus, fmt.Sprintf("Waits for #%d no more.", on.Num))
	t.emitTask(k)
	t.pumpTasks()
	return nil
}

// taskContext is what the first message of a run says about where the task
// stands in the graph: the stage it is part of, and the work it builds on
// with those tasks' reports.
func (t *Team) taskContext(k store.Task) string {
	g, err := LoadGraph(t.Store)
	if err != nil {
		return ""
	}
	var b strings.Builder
	if p, ok := g.Task(k.Parent); ok && k.Parent != "" {
		fmt.Fprintf(&b, "\n\nIt is part of task #%d %q:\n%s", p.Num, p.Title, oneLine(p.Brief, 1500))
	}
	var lines []string
	for _, h := range g.HeldBy(k.ID) {
		on, _ := g.Task(h.DependsOn)
		ks := g.Leaves(on.ID)
		if len(ks) == 0 {
			ks = []store.Task{on}
		}
		for _, w := range ks {
			line := fmt.Sprintf("- #%d %s (%s, by %s)", w.Num, w.Title, w.Status, t.authorName(w.BotID))
			if w.Branch != "" {
				line += ", on branch " + w.Branch
			}
			if w.Summary != "" {
				line += ": " + oneLine(w.Summary, 800)
			}
			lines = append(lines, line)
		}
	}
	if len(lines) > 0 {
		b.WriteString("\n\nIt builds on this work, which is ready:\n" + strings.Join(lines, "\n"))
	}
	return b.String()
}

// worktreeBase is where a task's new worktree starts: the branch of the one
// task it waits for when that one has a worktree of the same checkout and
// is not done yet (its work is not merged), else HEAD.
func (t *Team) worktreeBase(k store.Task) (base, note string) {
	g, err := LoadGraph(t.Store)
	if err != nil {
		return "HEAD", ""
	}
	deps := g.Deps(k.ID)
	if len(deps) != 1 || g.HasChildren(k.ID) {
		return "HEAD", ""
	}
	on, _ := g.Task(deps[0].DependsOn)
	if on.Branch == "" || on.Repo != k.Repo || g.HasChildren(on.ID) || on.Status == store.TaskDone {
		return "HEAD", ""
	}
	if exec.Command("git", "-C", k.Repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+on.Branch).Run() != nil {
		return "HEAD", ""
	}
	return on.Branch, fmt.Sprintf("Its worktree starts from %s, the branch of #%d, which it builds on.", on.Branch, on.Num)
}
