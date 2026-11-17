package host

import (
	"strconv"
	"time"

	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/team"
)

// TaskDetail is a task as its sheet shows it: the task, its runs, its
// timeline, the run at work and why a queued one waits.
type TaskDetail struct {
	Task    store.Task        `json:"task"`
	Runs    []store.TaskRun   `json:"runs"`
	Events  []store.TaskEvent `json:"events"`
	Live    *team.TaskLive    `json:"live,omitempty"`
	Waiting string            `json:"waiting"`
	// Its place in the graph: the stage it is part of, what it waits for
	// (its own edges and its stage's), what waits for it, and its subtasks
	// in steps (a step's tasks run side by side).
	Parent     *store.Task    `json:"parent,omitempty"`
	Deps       []TaskLink     `json:"deps"`
	Dependents []store.Task   `json:"dependents"`
	Steps      [][]store.Task `json:"steps"`
}

// TaskLink is a task waited for, and where that edge stands: resolved,
// waiting, or cancelled (it never resolves; the user removes it).
type TaskLink struct {
	Task        store.Task `json:"task"`
	State       string     `json:"state"`
	RequireDone bool       `json:"require_done"`
	Inherited   bool       `json:"inherited"` // its stage's, not its own
}

// TaskList lists the tasks a bot made or does ("" for every bot's), newest
// first; closed ones only with all. Archived ones are left out.
func (h *Host) TaskList(botID string, all bool) ([]store.Task, error) {
	return h.Store.Tasks(store.TaskFilter{Bot: botID, Open: !all, OnBoard: true})
}

// ArchiveTask puts a done or cancelled task away, with its subtasks.
func (h *Host) ArchiveTask(id string) error { return h.Team.ArchiveTask(id, store.User) }

// UnarchiveTask brings a task back to the board.
func (h *Host) UnarchiveTask(id string) error { return h.Team.UnarchiveTask(id) }

// ArchiveDays is the pref.task_archive_days setting: how many days a closed
// task stays quiet before it is archived, 0 for never.
func (h *Host) ArchiveDays() int {
	switch v := h.Store.Setting("pref.task_archive_days"); v {
	case "":
		return team.DefaultArchiveDays
	case "never":
		return 0
	default:
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return team.DefaultArchiveDays
		}
		return n
	}
}

// archiver archives quiet tasks when the host starts and every hour after,
// until stop closes.
func (h *Host) archiver(stop chan struct{}) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		h.Team.ArchiveStale(h.ArchiveDays(), time.Now())
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// TaskDetail reads one task in full.
func (h *Host) TaskDetail(id string) (TaskDetail, error) {
	k, err := h.Store.Task(id)
	if err != nil {
		return TaskDetail{}, err
	}
	d := TaskDetail{Task: k, Waiting: h.Team.TaskWaiting(id)}
	if d.Runs, err = h.Store.TaskRuns(id); err != nil {
		return TaskDetail{}, err
	}
	if d.Events, err = h.Store.TaskEvents(id, 0); err != nil {
		return TaskDetail{}, err
	}
	if l, ok := h.Team.TaskLive(id); ok {
		d.Live = &l
	}
	g, err := team.LoadGraph(h.Store)
	if err != nil {
		return TaskDetail{}, err
	}
	if p, ok := g.Task(k.Parent); ok && k.Parent != "" {
		d.Parent = &p
	}
	d.Deps = []TaskLink{}
	for _, held := range g.HeldBy(id) {
		on, _ := g.Task(held.DependsOn)
		d.Deps = append(d.Deps, TaskLink{Task: on, State: g.State(held.TaskDep), RequireDone: held.RequireDone, Inherited: held.Inherited})
	}
	d.Dependents = []store.Task{}
	for _, dep := range g.Dependents(id) {
		w, _ := g.Task(dep.TaskID)
		d.Dependents = append(d.Dependents, w)
	}
	d.Steps = g.PlanOf(g.Children(id)).Steps
	return d, nil
}

// SetTaskParent makes a task a subtask of another, or of none with "".
func (h *Host) SetTaskParent(id, parent string) error {
	_, err := h.Team.SetTaskParent(id, parent, store.User)
	return err
}

// AddTaskDep has a task wait for another (done only, with requireDone).
func (h *Host) AddTaskDep(id, on string, requireDone bool) error {
	return h.Team.AddTaskDep(id, on, requireDone, store.User)
}

// RemoveTaskDep has a task wait for another no more.
func (h *Host) RemoveTaskDep(id, on string) error { return h.Team.RemoveTaskDep(id, on, store.User) }

// CommentTask is the user's comment on a task: it reaches the run at work,
// or carries on a task in review, blocked or failed.
func (h *Host) CommentTask(id, text string) error {
	_, err := h.Team.CommentTask(id, store.User, text)
	return err
}

// SetTaskStatus is the user's move: done (accept), cancelled, backlog, or
// queued (start).
func (h *Host) SetTaskStatus(id, status string) error {
	_, err := h.Team.SetTaskStatus(id, status, store.User)
	return err
}

// StopTask stops a task's run.
func (h *Host) StopTask(id string) error { return h.Team.StopTask(id, store.User) }

// RerunTask starts a task over in a new session.
func (h *Host) RerunTask(id string) error {
	_, err := h.Team.RerunTask(id, store.User)
	return err
}

// DeleteTask removes a task that is not at work; its worktree stays.
func (h *Host) DeleteTask(id string) error { return h.Team.DeleteTask(id) }

// taskSlots is the pref.task_slots setting: how many task runs work at once.
func (h *Host) taskSlots() int {
	n, _ := strconv.Atoi(h.Store.Setting("pref.task_slots"))
	return n
}

// TaskBoard is every task at once, as the Tasks page shows them: the tasks
// (closed ones only with all), the edges between them, why each queued one
// waits, and which wait on the user (NeedsYou).
type TaskBoard struct {
	Tasks    []store.Task      `json:"tasks"`
	Deps     []store.TaskDep   `json:"deps"`
	Waiting  map[string]string `json:"waiting"`
	NeedsYou []string          `json:"needs_you"`
	Archived int               `json:"archived"` // how many are archived, shown or not
}

// TaskBoard reads the board: the open tasks and the closed subtasks of an
// open stage, whose plan shows them done; with closed, every task closed
// too; with archived, the archived ones as well.
func (h *Host) TaskBoard(closed, archived bool) (TaskBoard, error) {
	every, err := h.Store.Tasks(store.TaskFilter{})
	if err != nil {
		return TaskBoard{}, err
	}
	deps, err := h.Store.TaskDeps()
	if err != nil {
		return TaskBoard{}, err
	}
	g := team.NewGraph(every, deps)
	ks := []store.Task{}
	stowed := 0
	for _, k := range every {
		keep := closed || !store.Closed(k.Status)
		for _, a := range g.Ancestors(k.ID) {
			keep = keep || !store.Closed(a.Status)
		}
		if k.Archived != 0 {
			stowed++
			keep = archived
		}
		if keep {
			ks = append(ks, k)
		}
	}
	b := TaskBoard{Tasks: ks, Deps: deps, Waiting: map[string]string{}, NeedsYou: NeedsYou(g), Archived: stowed}
	for _, k := range ks {
		if k.Status == store.TaskQueued {
			if w := h.Team.TaskWaiting(k.ID); w != "" {
				b.Waiting[k.ID] = w
			}
		}
	}
	return b, nil
}

// NeedsYou are the tasks that wait on the user, oldest first: a task in
// review that is not a subtask (a stage's subtasks are reviewed with it),
// and one blocked or failed that does the work itself (a stage blocked is
// so for its subtask).
func NeedsYou(g *team.Graph) []string {
	out := []string{}
	for _, k := range g.All() {
		switch {
		case k.Status == store.TaskReview && k.Parent == "",
			(k.Status == store.TaskBlocked || k.Status == store.TaskFailed) && !g.HasChildren(k.ID):
			out = append(out, k.ID)
		}
	}
	return out
}
