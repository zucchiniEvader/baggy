package team

import (
	"errors"
	"fmt"
	"time"

	"github.com/zucchiniEvader/baggy/store"
)

// Archiving, after ../eta's tasks/archiver.ts: a done or cancelled task left
// quiet is put away, off the board and its lists but kept; anything new on
// its timeline brings it back (store.AddTaskEvent).

// DefaultArchiveDays is how long a closed task stays quiet before it is
// archived when nobody chose.
const DefaultArchiveDays = 7

// ArchiveDays are the choices the user has; 0 is never.
var ArchiveDays = []int{3, 7, 30, 0}

// ArchiveStale archives every task that may go, as of now: closed, quiet
// (no timeline line, no change) for days, with no run left, nothing open
// waiting for it, and the whole of its tree the same: its subtasks and its
// parents may go too, so a tree goes at once. It returns how many went.
func (t *Team) ArchiveStale(days int, now time.Time) int {
	if days <= 0 {
		return 0
	}
	g, err := LoadGraph(t.Store)
	if err != nil {
		return 0
	}
	last, err := t.Store.LastTaskEvents()
	if err != nil {
		return 0
	}
	cutoff := ms(now.Add(-time.Duration(days) * 24 * time.Hour))
	memo := map[string]bool{}
	var quiet func(id string) bool // the task itself and what is under it
	quiet = func(id string) bool {
		if v, ok := memo[id]; ok {
			return v
		}
		memo[id] = false
		k, _ := g.Task(id)
		ok := k.Archived != 0 || store.Closed(k.Status) && max(k.Updated, last[id]) < cutoff && t.liveTask(id) == nil && t.queuedRun(id) == nil
		for _, d := range g.Dependents(id) {
			if w, _ := g.Task(d.TaskID); !store.Closed(w.Status) {
				ok = false
			}
		}
		for _, c := range g.Children(id) {
			ok = ok && quiet(c.ID)
		}
		memo[id] = ok
		return ok
	}
	n := 0
	for _, k := range g.All() {
		if k.Archived != 0 || !quiet(k.ID) {
			continue
		}
		up := true
		for _, a := range g.Ancestors(k.ID) {
			up = up && quiet(a.ID)
		}
		if up && t.Store.SetArchived(k.ID, store.ArchivedAuto) == nil {
			n++
		}
	}
	if n > 0 {
		t.emit(Event{Kind: EventTask})
	}
	return n
}

// ArchiveTask puts a closed task away, with the tasks under it.
func (t *Team) ArchiveTask(id, by string) error {
	k, err := t.findTask(id)
	if err != nil {
		return err
	}
	if !store.Closed(k.Status) {
		return fmt.Errorf("#%d is %s: only a done or cancelled task is archived", k.Num, k.Status)
	}
	g, err := LoadGraph(t.Store)
	if err != nil {
		return err
	}
	for _, d := range g.Descendants(k.ID) {
		if !store.Closed(d.Status) {
			return fmt.Errorf("its subtask #%d is %s still", d.Num, d.Status)
		}
	}
	for _, x := range append([]store.Task{k}, g.Descendants(k.ID)...) {
		if x.Archived == 0 {
			if err := t.Store.SetArchived(x.ID, by); err != nil {
				return err
			}
		}
	}
	t.emitTask(k)
	return nil
}

// UnarchiveTask brings a task back to the board, with the tasks under it.
func (t *Team) UnarchiveTask(id string) error {
	k, err := t.findTask(id)
	if err != nil {
		return err
	}
	if k.Archived == 0 {
		return errors.New("it is on the board")
	}
	g, err := LoadGraph(t.Store)
	if err != nil {
		return err
	}
	for _, x := range append([]store.Task{k}, g.Descendants(k.ID)...) {
		if x.Archived != 0 {
			t.Store.SetArchived(x.ID, "")
		}
	}
	t.emitTask(k)
	return nil
}
