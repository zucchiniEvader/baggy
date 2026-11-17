package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/zucchiniEvader/baggy/agent"
)

// Task statuses.
const (
	TaskBacklog   = "backlog"   // kept for later: nothing runs until it is started
	TaskQueued    = "queued"    // a run waits for a slot
	TaskRunning   = "running"   // a run is at work
	TaskReview    = "review"    // the executor reported it done: the user accepts or comments
	TaskBlocked   = "blocked"   // the executor needs the user, or was stopped: a comment continues it
	TaskFailed    = "failed"    // the last run failed: a comment continues it, a rerun starts over
	TaskDone      = "done"      // accepted
	TaskCancelled = "cancelled" // dropped
)

// TaskStatuses are every task status, in board order.
var TaskStatuses = []string{TaskRunning, TaskQueued, TaskBlocked, TaskReview, TaskFailed, TaskBacklog, TaskDone, TaskCancelled}

// Closed reports whether a status is an end: done or cancelled.
func Closed(status string) bool { return status == TaskDone || status == TaskCancelled }

// Run statuses.
const (
	RunQueued  = "queued"
	RunRunning = "running"
	RunDone    = "done"    // ended with finish_task
	RunFailed  = "failed"  // ended without a report, or by an error, a timeout, a restart
	RunStopped = "stopped" // stopped by the user or a bot
)

// Task event kinds.
const (
	EventComment = "comment" // someone wrote on the task: the executor reads it
	EventNote    = "note"    // the executor's own line for the user (task_note)
	EventStatus  = "status"  // its status changed
	EventRun     = "run"     // a run was queued, started or ended
	EventReport  = "report"  // the executor's finish_task summary
	EventArchive = "archive" // put away or brought back; the only kind that does not bring an archived task back
)

// ArchivedAuto is ArchivedBy for a task the app put away itself.
const ArchivedAuto = "auto"

// Task is a piece of work a bot does on its own, outside any chat: it runs
// in a session of its own, reports with finish_task, and continues in that
// session when someone comments.
type Task struct {
	ID        string `json:"id"`
	Num       int64  `json:"num"` // #12, never reused
	Title     string `json:"title"`
	Brief     string `json:"brief"` // the goal, what is decided, how to check it: all the executor knows
	Status    string `json:"status"`
	BotID     string `json:"bot_id"`     // the executor
	CreatedBy string `json:"created_by"` // a bot id, or User
	ChatID    string `json:"chat_id"`    // where it came from, where its reports go
	Dir       string `json:"dir"`        // where it works: a folder, or its worktree
	Repo      string `json:"repo"`       // with a worktree, the checkout it branched from
	Branch    string `json:"branch"`     // with a worktree, its branch
	// ClaudeCode has the executor hand the coding to Claude Code, whose
	// session (Session) the task keeps.
	ClaudeCode bool   `json:"claude_code"`
	Session    string `json:"session"`
	Summary    string `json:"summary"` // the newest finish_task summary
	// AssignedBy is the coordinator whose assignment the task takes on
	// (tasks assign); its reports go to the chat it assigned from.
	AssignedBy string `json:"assigned_by"`
	Assignment string `json:"assignment"` // its id; one task per assignment
	// Parent is the task this one is a subtask of: a task with subtasks does
	// not run, and takes its status from them (team/graph.go).
	Parent string `json:"parent"`
	// Archived is when the task was put away (0: on the board), by
	// ArchivedBy: ArchivedAuto, User or a bot. Anything new on its timeline
	// brings it back.
	Archived   int64  `json:"archived"`
	ArchivedBy string `json:"archived_by"`
	Created    int64  `json:"created"`
	Updated    int64  `json:"updated"`
}

// TaskDep is an edge of the task graph: TaskID does not start before
// DependsOn is in review or done (done only, with RequireDone).
type TaskDep struct {
	TaskID      string `json:"task_id"`
	DependsOn   string `json:"depends_on"`
	RequireDone bool   `json:"require_done"`
	Created     int64  `json:"created"`
}

// TaskRun is one attempt of the executor's at a task.
type TaskRun struct {
	ID     string `json:"id"`
	TaskID string `json:"task_id"`
	Status string `json:"status"`
	// Reason is why it failed or stopped; "restart" when the app stopped
	// while it worked.
	Reason string `json:"reason"`
	// Continues is the run it carries on from, in the same session; ""
	// for a first run or a rerun.
	Continues string `json:"continues"`
	Created   int64  `json:"created"`
	Started   int64  `json:"started"`
	Ended     int64  `json:"ended"`
	Steps     int    `json:"steps"` // tool calls
}

// TaskEvent is a line of a task's timeline.
type TaskEvent struct {
	TaskID  string `json:"task_id"`
	Seq     int64  `json:"seq"`
	Author  string `json:"author"` // User, a bot id, or System
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	Created int64  `json:"created"`
}

// TaskFilter narrows Tasks.
type TaskFilter struct {
	Bot    string // executed, created or assigned by this bot
	Chat   string // came from this chat
	Open   bool   // neither done nor cancelled
	Parent string // subtasks of this task
	// OnBoard leaves archived tasks out.
	OnBoard bool
}

const taskCols = `id, num, title, brief, status, bot_id, created_by, chat_id, dir, repo, branch, claude_code, session, summary, created, updated, assigned_by, assignment, parent, archived, archived_by`

func scanTask(sc interface{ Scan(...any) error }) (Task, error) {
	var t Task
	err := sc.Scan(&t.ID, &t.Num, &t.Title, &t.Brief, &t.Status, &t.BotID, &t.CreatedBy, &t.ChatID, &t.Dir, &t.Repo, &t.Branch,
		&t.ClaudeCode, &t.Session, &t.Summary, &t.Created, &t.Updated, &t.AssignedBy, &t.Assignment, &t.Parent, &t.Archived, &t.ArchivedBy)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return t, err
}

// CreateTask stores a new task with the next number.
func (s *Store) CreateTask(t Task) (Task, error) {
	t.Title, t.Brief = strings.TrimSpace(t.Title), strings.TrimSpace(t.Brief)
	if t.Title == "" || t.Brief == "" {
		return Task{}, errors.New("a task needs a title and a brief")
	}
	if t.BotID == "" {
		return Task{}, errors.New("a task needs a bot to do it")
	}
	if t.Status == "" {
		t.Status = TaskBacklog
	}
	t.ID = NewID("task")
	t.Created = now()
	t.Updated = t.Created
	tx, err := s.db.Begin()
	if err != nil {
		return Task{}, err
	}
	defer tx.Rollback()
	// Numbers only grow: the highest one ever given is kept in settings, so
	// deleting the newest task does not hand its number out again.
	var last int64
	var v string
	if tx.QueryRow(`SELECT value FROM settings WHERE key = 'task.last_num'`).Scan(&v) == nil {
		json.Unmarshal([]byte(v), &last)
	}
	var top sql.NullInt64
	tx.QueryRow(`SELECT MAX(num) FROM tasks`).Scan(&top)
	t.Num = max(last, top.Int64) + 1
	if _, err := tx.Exec(`INSERT INTO settings(key, value) VALUES('task.last_num', ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, t.Num); err != nil {
		return Task{}, err
	}
	if _, err := tx.Exec(`INSERT INTO tasks(`+taskCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		t.ID, t.Num, t.Title, t.Brief, t.Status, t.BotID, t.CreatedBy, t.ChatID, t.Dir, t.Repo, t.Branch,
		t.ClaudeCode, t.Session, t.Summary, t.Created, t.Updated, t.AssignedBy, t.Assignment, t.Parent, t.Archived, t.ArchivedBy); err != nil {
		return Task{}, err
	}
	return t, tx.Commit()
}

// UpdateTask writes every field of t but its id, number and creation.
func (s *Store) UpdateTask(t Task) (Task, error) {
	t.Title, t.Brief = strings.TrimSpace(t.Title), strings.TrimSpace(t.Brief)
	if t.Title == "" || t.Brief == "" {
		return Task{}, errors.New("a task needs a title and a brief")
	}
	t.Updated = now()
	res, err := s.db.Exec(`UPDATE tasks SET title=?, brief=?, status=?, bot_id=?, chat_id=?, dir=?, repo=?, branch=?,
		claude_code=?, session=?, summary=?, updated=?, parent=? WHERE id=?`,
		t.Title, t.Brief, t.Status, t.BotID, t.ChatID, t.Dir, t.Repo, t.Branch, t.ClaudeCode, t.Session, t.Summary, t.Updated, t.Parent, t.ID)
	return t, notFound(res, err)
}

// Task finds a task by id.
func (s *Store) Task(id string) (Task, error) {
	return scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE id = ?`, id))
}

// TaskByNum finds a task by its number.
func (s *Store) TaskByNum(n int64) (Task, error) {
	return scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE num = ?`, n))
}

// Tasks lists tasks, newest first.
func (s *Store) Tasks(f TaskFilter) ([]Task, error) {
	q := `SELECT ` + taskCols + ` FROM tasks WHERE 1=1`
	var args []any
	if f.Bot != "" {
		q += ` AND (bot_id = ? OR created_by = ? OR assigned_by = ?)`
		args = append(args, f.Bot, f.Bot, f.Bot)
	}
	if f.Chat != "" {
		q += ` AND chat_id = ?`
		args = append(args, f.Chat)
	}
	if f.Open {
		q += ` AND status NOT IN ('done', 'cancelled')`
	}
	if f.Parent != "" {
		q += ` AND parent = ?`
		args = append(args, f.Parent)
	}
	if f.OnBoard {
		q += ` AND archived = 0`
	}
	rows, err := s.db.Query(q+` ORDER BY num DESC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteTask removes a task with its runs, timeline, transcript and edges;
// its subtasks stay, with no parent.
func (s *Store) DeleteTask(id string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE tasks SET parent = '' WHERE parent = ?`, id); err != nil {
		return err
	}
	res, err := tx.Exec(`DELETE FROM tasks WHERE id = ?`, id)
	if err := notFound(res, err); err != nil {
		return err
	}
	return tx.Commit()
}

// ---- the graph ----

// SetTaskDep adds an edge, or changes its RequireDone.
func (s *Store) SetTaskDep(taskID, dependsOn string, requireDone bool) error {
	_, err := s.db.Exec(`INSERT INTO task_deps(task_id, depends_on, require_done, created) VALUES(?,?,?,?)
		ON CONFLICT(task_id, depends_on) DO UPDATE SET require_done = excluded.require_done`, taskID, dependsOn, requireDone, now())
	return err
}

// RemoveTaskDep removes an edge.
func (s *Store) RemoveTaskDep(taskID, dependsOn string) error {
	res, err := s.db.Exec(`DELETE FROM task_deps WHERE task_id = ? AND depends_on = ?`, taskID, dependsOn)
	return notFound(res, err)
}

// TaskDeps lists every edge, oldest first.
func (s *Store) TaskDeps() ([]TaskDep, error) {
	rows, err := s.db.Query(`SELECT task_id, depends_on, require_done, created FROM task_deps ORDER BY created, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskDep{}
	for rows.Next() {
		var d TaskDep
		if err := rows.Scan(&d.TaskID, &d.DependsOn, &d.RequireDone, &d.Created); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ---- assignments ----

// Assignment is a coordinator's instruction to a teammate to take work on
// as a task of its own (tasks assign).
type Assignment struct {
	ID      string `json:"id"`
	By      string `json:"by"`   // the coordinator
	To      string `json:"to"`   // who takes it on
	Chat    string `json:"chat"` // where the coordinator assigned it: the tasks' reports go there
	Text    string `json:"text"`
	Created int64  `json:"created"`
}

// AddAssignment stores an assignment.
func (s *Store) AddAssignment(a Assignment) (Assignment, error) {
	a.ID, a.Created = NewID("asg"), now()
	_, err := s.db.Exec(`INSERT INTO task_assignments(id, by_bot, to_bot, chat_id, text, created) VALUES(?,?,?,?,?,?)`,
		a.ID, a.By, a.To, a.Chat, a.Text, a.Created)
	return a, err
}

// Assignment finds an assignment by id.
func (s *Store) Assignment(id string) (Assignment, error) {
	var a Assignment
	err := s.db.QueryRow(`SELECT id, by_bot, to_bot, chat_id, text, created FROM task_assignments WHERE id = ?`, strings.TrimSpace(id)).
		Scan(&a.ID, &a.By, &a.To, &a.Chat, &a.Text, &a.Created)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return a, err
}

// TaskFor is the task an assignment was taken on as.
func (s *Store) TaskFor(assignment string) (Task, error) {
	return scanTask(s.db.QueryRow(`SELECT `+taskCols+` FROM tasks WHERE assignment = ? AND assignment != ''`, assignment))
}

// ---- runs ----

const runCols = `id, task_id, status, reason, continues, created, started, ended, steps`

func scanRun(sc interface{ Scan(...any) error }) (TaskRun, error) {
	var r TaskRun
	err := sc.Scan(&r.ID, &r.TaskID, &r.Status, &r.Reason, &r.Continues, &r.Created, &r.Started, &r.Ended, &r.Steps)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNotFound
	}
	return r, err
}

// AddTaskRun queues a run of a task.
func (s *Store) AddTaskRun(taskID, continues string) (TaskRun, error) {
	r := TaskRun{ID: NewID("run"), TaskID: taskID, Status: RunQueued, Continues: continues, Created: now()}
	_, err := s.db.Exec(`INSERT INTO task_runs(`+runCols+`) VALUES(?,?,?,?,?,?,?,?,?)`,
		r.ID, r.TaskID, r.Status, r.Reason, r.Continues, r.Created, r.Started, r.Ended, r.Steps)
	return r, err
}

// UpdateTaskRun writes a run's status, reason, times and steps.
func (s *Store) UpdateTaskRun(r TaskRun) error {
	res, err := s.db.Exec(`UPDATE task_runs SET status=?, reason=?, started=?, ended=?, steps=? WHERE id=?`,
		r.Status, r.Reason, r.Started, r.Ended, r.Steps, r.ID)
	return notFound(res, err)
}

// TaskRuns lists a task's runs ("" for every task's), oldest first.
func (s *Store) TaskRuns(taskID string) ([]TaskRun, error) {
	q, args := `SELECT `+runCols+` FROM task_runs ORDER BY created, rowid`, []any{}
	if taskID != "" {
		q, args = `SELECT `+runCols+` FROM task_runs WHERE task_id = ? ORDER BY created, rowid`, []any{taskID}
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RunsIn lists the runs in a status, oldest first: the queue.
func (s *Store) RunsIn(status string) ([]TaskRun, error) {
	rows, err := s.db.Query(`SELECT `+runCols+` FROM task_runs WHERE status = ? ORDER BY created, rowid`, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskRun{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---- timeline ----

// SetArchived puts a task away (by: ArchivedAuto, User or a bot) or, with
// by "", brings it back; either way a line on its timeline says so.
func (s *Store) SetArchived(taskID, by string) error {
	at, text := now(), "Archived."
	if by == "" {
		at, text = 0, "Back on the board."
	} else if by == ArchivedAuto {
		text = "Archived: closed and quiet for a while."
	}
	res, err := s.db.Exec(`UPDATE tasks SET archived = ?, archived_by = ? WHERE id = ?`, at, by, taskID)
	if err := notFound(res, err); err != nil {
		return err
	}
	author := by
	if by == "" || by == ArchivedAuto {
		author = System
	}
	_, err = s.AddTaskEvent(taskID, author, EventArchive, text)
	return err
}

// LastTaskEvents is each task's newest timeline line (ms), by task id.
func (s *Store) LastTaskEvents() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT task_id, MAX(created) FROM task_events GROUP BY task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// AddTaskEvent appends a line to a task's timeline. Anything but archiving
// itself brings an archived task back to the board.
func (s *Store) AddTaskEvent(taskID, author, kind, text string) (TaskEvent, error) {
	e := TaskEvent{TaskID: taskID, Author: author, Kind: kind, Text: text, Created: now()}
	if kind != EventArchive {
		if res, err := s.db.Exec(`UPDATE tasks SET archived = 0, archived_by = '' WHERE id = ? AND archived != 0`, taskID); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				defer s.AddTaskEvent(taskID, System, EventArchive, "Back on the board: something new happened on it.")
			}
		}
	}
	err := s.db.QueryRow(`INSERT INTO task_events(task_id, seq, author, kind, text, created)
		VALUES(?, (SELECT COALESCE(MAX(seq), 0) + 1 FROM task_events WHERE task_id = ?), ?, ?, ?, ?) RETURNING seq`,
		taskID, taskID, author, kind, text, e.Created).Scan(&e.Seq)
	return e, err
}

// TaskEvents lists a task's timeline after a sequence, oldest first.
func (s *Store) TaskEvents(taskID string, after int64) ([]TaskEvent, error) {
	rows, err := s.db.Query(`SELECT task_id, seq, author, kind, text, created FROM task_events WHERE task_id = ? AND seq > ? ORDER BY seq`, taskID, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskEvent{}
	for rows.Next() {
		var e TaskEvent
		if err := rows.Scan(&e.TaskID, &e.Seq, &e.Author, &e.Kind, &e.Text, &e.Created); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- the executor's session ----

// TaskMessages is the transcript of a task's session: everything its runs
// said and did, the newest compaction summary first when there is one.
func (s *Store) TaskMessages(taskID string) ([]agent.Message, error) {
	rows, err := s.db.Query(`SELECT body FROM task_messages WHERE task_id = ? ORDER BY seq`, taskID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []agent.Message
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var m agent.Message
		if err := json.Unmarshal([]byte(body), &m); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// AppendTaskMessages adds messages to a task's session.
func (s *Store) AppendTaskMessages(taskID string, msgs ...agent.Message) error {
	return s.writeTaskMessages(taskID, false, msgs)
}

// SetTaskMessages replaces a task's session: after a compaction, or empty
// for a rerun.
func (s *Store) SetTaskMessages(taskID string, msgs []agent.Message) error {
	return s.writeTaskMessages(taskID, true, msgs)
}

func (s *Store) writeTaskMessages(taskID string, replace bool, msgs []agent.Message) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if replace {
		if _, err := tx.Exec(`DELETE FROM task_messages WHERE task_id = ?`, taskID); err != nil {
			return err
		}
	}
	var top sql.NullInt64
	tx.QueryRow(`SELECT MAX(seq) FROM task_messages WHERE task_id = ?`, taskID).Scan(&top)
	for i, m := range msgs {
		body, err := json.Marshal(m)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO task_messages(task_id, seq, body) VALUES(?,?,?)`, taskID, top.Int64+int64(i)+1, string(body)); err != nil {
			return err
		}
	}
	return tx.Commit()
}
