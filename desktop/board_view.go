package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/zucchiniEvader/baggy/host"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/team"
)

// taskSheet shows one task.
type taskSheet struct {
	open    bool
	id      string
	comment string
	err     string
}

// taskStatusText is a task status in words.
func taskStatusText(s string) string {
	switch s {
	case store.TaskBacklog:
		return L("Backlog")
	case store.TaskQueued:
		return L("Queued")
	case store.TaskRunning:
		return L("Working")
	case store.TaskReview:
		return L("Ready for review")
	case store.TaskBlocked:
		return L("Needs you")
	case store.TaskFailed:
		return L("Failed")
	case store.TaskDone:
		return L("Done")
	case store.TaskCancelled:
		return L("Cancelled")
	}
	return s
}

// taskIcon is a task's status as an icon in its color: red for a failure,
// green for done, orange where it waits on the user, a spinner at work.
func (a *app) taskIcon(c *ui.Context, status string) {
	t := c.Theme()
	p := pal(c)
	ui.Box(c).Size(20, 20).Center().Shrink(0).Children(func() {
		switch status {
		case store.TaskRunning:
			ui.Spinner(c).Size(12, 12)
		case store.TaskDone:
			ui.Icon(c, iconCheckCircle).FontSize(iconSize).TextColor(p.greenBar)
		case store.TaskFailed:
			ui.Icon(c, iconXCircle).FontSize(iconSize).TextColor(p.redBar)
		case store.TaskReview, store.TaskBlocked:
			ui.Icon(c, iconAlert).FontSize(iconSize).TextColor(p.orange)
		case store.TaskQueued:
			ui.Icon(c, iconClock).FontSize(iconSize).TextColor(t.TextMuted)
		default:
			ui.Icon(c, iconCircle).FontSize(iconSize).TextColor(t.TextMuted)
		}
	})
}

// tasksDetails is the Tasks section of a bot's inspector: the open tasks it
// made or does, the ones that wait on the user first.
func (a *app) tasksDetails(c *ui.Context, b store.Bot) {
	t := c.Theme()
	ks, _ := a.rt.TaskList(b.ID, false)
	inspectorSection(c, L("Tasks"), func() {
		if len(ks) == 0 {
			empty := L("Ask %s in chat to take on something long as a task: it works on its own and reports back.", b.Name)
			if team.IsCoordinator(b) {
				empty = L("%s does no tasks itself: it assigns them to teammates, and their reports come back to it.", b.Name)
			}
			ui.Text(c, empty).FontSize(12).LineHeight(1.45).TextColor(t.TextMuted).Padding(0, inspectorInset)
			return
		}
		order := map[string]int{}
		for i, s := range []string{store.TaskBlocked, store.TaskReview, store.TaskFailed, store.TaskRunning, store.TaskQueued, store.TaskBacklog} {
			order[s] = i
		}
		sorted := append([]store.Task(nil), ks...)
		for i := 1; i < len(sorted); i++ { // stable, by status
			for j := i; j > 0 && order[sorted[j].Status] < order[sorted[j-1].Status]; j-- {
				sorted[j], sorted[j-1] = sorted[j-1], sorted[j]
			}
		}
		nums := map[string]int64{}
		if all, err := a.rt.TaskList("", false); err == nil {
			for _, x := range all {
				nums[x.ID] = x.Num
			}
		}
		ui.Column(c).Gap(1).Children(func() {
			for _, k := range sorted {
				k := k
				row := ui.Row(c.Key("task-"+k.ID)).Height(40).Gap(8).AlignItems(ui.Center).Padding(0, 8).Radius(rowRadius).Label(k.Title)
				styleRow(row, t, rowPlain)
				if row.Clicked() {
					a.task = &taskSheet{open: true, id: k.ID}
				}
				row.Children(func() {
					a.taskIcon(c, k.Status)
					ui.Column(c).Grow(1).MinWidth(0).Children(func() {
						ui.Text(c, fmt.Sprintf("#%d %s", k.Num, k.Title)).FontSize(13).SingleLine().MinWidth(0)
						line := taskStatusText(k.Status)
						if k.BotID != b.ID {
							line += " · " + a.name(k.BotID)
						}
						if k.AssignedBy != "" && k.AssignedBy != b.ID {
							line += " · " + L("assigned by %s", a.name(k.AssignedBy))
						}
						if p, ok := nums[k.Parent]; ok {
							line += " · " + L("part of #%d", p)
						}
						ui.Text(c, line).FontSize(11).TextColor(t.TextMuted).SingleLine().MinWidth(0)
					})
				})
			}
		})
	})
}

func (a *app) taskAuthor(id string) string {
	switch id {
	case store.User:
		return L("You")
	case store.System:
		return "Baggy"
	}
	return a.name(id)
}

func (a *app) taskSheetView(c *ui.Context) {
	t := c.Theme()
	f := a.task
	d, err := a.rt.TaskDetail(f.id)
	if err != nil {
		f.open = false
		return
	}
	k := d.Task
	sub := taskStatusText(k.Status) + " · " + a.name(k.BotID)
	if k.Archived != 0 {
		sub += " · " + L("archived")
	}
	if d.Waiting != "" {
		sub += " · " + d.Waiting
	}
	ui.Modal(c, &f.open, func() {
		dialogBody(c, 600, 14).Children(func() {
			dialogTitle(c, fmt.Sprintf("#%d %s", k.Num, k.Title), sub)
			ui.Scroll(c).MaxHeight(460).Children(func() {
				ui.Column(c).Gap(14).Children(func() {
					ui.Form(c, func() {
						where := k.Dir
						if k.Branch != "" {
							where = L("%s, branch %s of %s", k.Dir, k.Branch, k.Repo)
						}
						ui.Field(c, L("Folder"), func() { ui.Text(c, where).FontSize(12).Selectable().MinWidth(0) })
						if k.ClaudeCode {
							ui.Field(c, L("Coding"), func() { ui.Text(c, L("Claude Code")) })
						}
						if k.CreatedBy != k.BotID {
							ui.Field(c, L("From"), func() { ui.Text(c, a.taskAuthor(k.CreatedBy)) })
						}
						if k.AssignedBy != "" {
							ui.Field(c, L("Assigned by"), func() { ui.Text(c, a.taskAuthor(k.AssignedBy)) })
						}
					})
					if l := d.Live; l != nil {
						ui.Column(c).Gap(4).Children(func() {
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Spinner(c).Size(12, 12)
								ui.Text(c, L("Working for %s, %d steps", elapsed(l.Took), l.StepsIn)).FontSize(12).TextColor(t.TextMuted)
							})
							if len(l.Steps) > 0 {
								codeBlock(c, strings.Join(l.Steps, "\n"))
							}
							if l.Text != "" {
								ui.Text(c, oneLine(l.Text, 240)).FontSize(12).TextColor(t.TextMuted).MaxLines(3)
							}
						})
					}
					if k.Summary != "" {
						taskBlock(c, L("Last report"), k.Summary)
					}
					taskBlock(c, L("Brief"), k.Brief)
					a.taskGraph(c, f, d)
					a.taskTimeline(c, d)
				})
			})
			if !store.Closed(k.Status) && len(d.Steps) == 0 {
				textArea(c, &f.comment, L("Comment: what to change, or what it asked for"), 2, 6)
			}
			if f.err != "" {
				ui.Text(c, f.err).FontSize(12).TextColor(pal(c).red)
			}
			a.taskButtons(c, f, d)
		})
	})
}

func taskBlock(c *ui.Context, title, text string) {
	ui.Column(c).Gap(4).Children(func() {
		ui.Text(c, title).FontSize(11).FontWeight(600).TextColor(c.Theme().TextMuted)
		ui.Text(c, text).FontSize(13).LineHeight(1.5).Selectable()
	})
}

// taskTimeline is a task's comments, notes and runs, newest last.
func (a *app) taskTimeline(c *ui.Context, d host.TaskDetail) {
	t := c.Theme()
	evs := d.Events
	if len(evs) == 0 {
		return
	}
	ui.Column(c).Gap(6).Children(func() {
		ui.Text(c, L("Timeline")).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
		for _, e := range evs[max(0, len(evs)-40):] {
			e := e
			ui.Column(c.Key(e.Seq)).Gap(1).Children(func() {
				ui.Row(c).Gap(6).Children(func() {
					ui.Text(c, a.taskAuthor(e.Author)).FontSize(12).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
					ui.Text(c, time.UnixMilli(e.Created).Format("Jan 2 15:04")).FontSize(11).TextColor(t.TextMuted).Shrink(0)
				})
				text := ui.Text(c, e.Text).FontSize(12).LineHeight(1.45).Selectable()
				if e.Kind == store.EventRun || e.Kind == store.EventStatus {
					text.TextColor(t.TextMuted)
				}
			})
		}
	})
}

// taskButtons are the sheet's actions for the task as it stands.
func (a *app) taskButtons(c *ui.Context, f *taskSheet, d host.TaskDetail) {
	k := d.Task
	stage := len(d.Steps) > 0 // it takes its status from its subtasks
	working := d.Live != nil || k.Status == store.TaskQueued || stage && k.Status == store.TaskRunning
	run := func(err error) {
		if err != nil {
			f.err = err.Error()
			return
		}
		f.err = ""
	}
	ui.Row(c).Gap(8).Children(func() {
		if store.Closed(k.Status) && k.Archived == 0 && button(c, L("Archive")).Tooltip(L("Put it away: off the board, kept")).Clicked() {
			go func() { err := a.rt.ArchiveTask(k.ID); a.post(func() { run(err) }) }()
		}
		if k.Archived != 0 && button(c, L("Unarchive")).Clicked() {
			go func() { err := a.rt.UnarchiveTask(k.ID); a.post(func() { run(err) }) }()
		}
		if !working && textButton(c, L("Delete"), danger, false).Clicked() {
			f.open = false
			id, title := k.ID, k.Title
			a.ask(L("Delete %s?", title), L("Its runs and timeline go too. A worktree stays on disk."), L("Delete"), func() { a.do(a.rt.DeleteTask(id)) })
		}
		ui.Spacer(c)
		if !store.Closed(k.Status) && button(c, L("Cancel Task")).Clicked() {
			go func() { err := a.rt.SetTaskStatus(k.ID, store.TaskCancelled); a.post(func() { run(err) }) }()
		}
		if working && button(c, L("Stop")).Clicked() {
			go func() { err := a.rt.StopTask(k.ID); a.post(func() { run(err) }) }()
		}
		if !working && !stage && (k.Status == store.TaskFailed || k.Status == store.TaskBlocked || k.Status == store.TaskReview) &&
			button(c, L("Start Over")).Tooltip(L("A new session that remembers nothing of the last")).Clicked() {
			run(a.rt.RerunTask(k.ID))
		}
		if !store.Closed(k.Status) && strings.TrimSpace(f.comment) != "" {
			if button(c, L("Comment")).Clicked() {
				if err := a.rt.CommentTask(k.ID, f.comment); err != nil {
					f.err = err.Error()
				} else {
					f.comment, f.err = "", ""
				}
			}
		}
		switch {
		case k.Status == store.TaskBacklog:
			if primaryButton(c, L("Start"), false).Clicked() {
				run(a.rt.SetTaskStatus(k.ID, store.TaskQueued))
			}
		case k.Status == store.TaskReview:
			if primaryButton(c, L("Accept"), false).Clicked() {
				run(a.rt.SetTaskStatus(k.ID, store.TaskDone))
			}
		}
	})
}

// taskGraph is a task's place among others: the stage it is part of, what it
// waits for, what waits for it, and its subtasks step by step. A row opens
// that task's sheet.
func (a *app) taskGraph(c *ui.Context, f *taskSheet, d host.TaskDetail) {
	t := c.Theme()
	open := func(k store.Task, extra string) {
		row := ui.Row(c.Key("link-"+k.ID)).Height(32).Gap(8).AlignItems(ui.Center).Padding(0, 6).Radius(rowRadius).Label(k.Title)
		styleRow(row, t, rowPlain)
		if row.Clicked() {
			f.id, f.comment, f.err = k.ID, "", ""
		}
		row.Children(func() {
			a.taskIcon(c, k.Status)
			ui.Text(c, fmt.Sprintf("#%d %s", k.Num, k.Title)).FontSize(12).SingleLine().Shrink(1).MinWidth(0)
			line := taskStatusText(k.Status) + " · " + a.name(k.BotID)
			if extra != "" {
				line += " · " + extra
			}
			ui.Text(c, line).FontSize(11).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
		})
	}
	section := func(title string, body func()) {
		ui.Column(c).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
			body()
		})
	}
	if p := d.Parent; p != nil {
		section(L("Part of"), func() { open(*p, "") })
	}
	if len(d.Deps) > 0 {
		section(L("Waits for"), func() {
			for _, l := range d.Deps {
				l := l
				state := map[string]string{team.DepResolved: L("ready"), team.DepWaiting: L("not ready"), team.DepCancelled: L("cancelled: it never starts by itself")}[l.State]
				if l.RequireDone {
					state += " · " + L("must be done")
				}
				if l.Inherited {
					state += " · " + L("through its stage")
				}
				ui.Row(c.Key("dep-" + l.Task.ID)).Gap(4).AlignItems(ui.Center).Children(func() {
					ui.Box(c).Grow(1).MinWidth(0).Children(func() { open(l.Task, state) })
					if !l.Inherited && !store.Closed(d.Task.Status) && textButton(c, L("Remove"), ghost, false).Tooltip(L("Stop waiting for it")).Clicked() {
						id, on := d.Task.ID, l.Task.ID
						go func() { err := a.rt.RemoveTaskDep(id, on); a.post(func() { a.showErr(f, err) }) }()
					}
				})
			}
		})
	}
	if len(d.Dependents) > 0 {
		section(L("Waited for by"), func() {
			for _, w := range d.Dependents {
				open(w, "")
			}
		})
	}
	for i, step := range d.Steps {
		title := L("Step %d", i+1)
		switch {
		case len(step) > 1:
			title += " · " + L("side by side")
		case i > 0:
			title += " · " + L("after step %d", i)
		}
		section(title, func() {
			for _, k := range step {
				open(k, "")
			}
		})
	}
}

func (a *app) showErr(f *taskSheet, err error) {
	if err != nil {
		f.err = err.Error()
	} else {
		f.err = ""
	}
}
