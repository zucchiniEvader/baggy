package main

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/zucchiniEvader/baggy/host"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/team"
)

// pageTasks is the Tasks page: every bot's tasks, as a list by status or
// as the plan of each stage, after ../eta's board (docs/tasks.md).
const pageTasks = "tasks"

// boardPage is the Tasks page's state, and the board as last read: it is
// read again after a task event (stale), not every frame.
type boardPage struct {
	plan   bool   // the plan view, else the list
	bot    string // only this bot's tasks; "" for every bot's
	closed bool   // done and cancelled ones too
	stowed bool   // archived ones too

	read map[[2]bool]*host.TaskBoard // by closed, stowed
}

func (b *boardPage) stale() { b.read = nil }

// taskBoard is the board, read once until a task changes.
func (a *app) taskBoard(closed, stowed bool) host.TaskBoard {
	key := [2]bool{closed, stowed}
	if b := a.board.read[key]; b != nil {
		return *b
	}
	tb, err := a.rt.TaskBoard(closed, stowed)
	if err != nil {
		return host.TaskBoard{Waiting: map[string]string{}}
	}
	if a.board.read == nil {
		a.board.read = map[[2]bool]*host.TaskBoard{}
	}
	a.board.read[key] = &tb
	return tb
}

// shows reports whether the board's filters keep a task closed or archived.
func (b *boardPage) shows(k store.Task) bool {
	switch {
	case k.Archived != 0:
		return b.stowed
	case store.Closed(k.Status):
		return b.closed
	}
	return true
}

// archiveMenu is the page's More: what the board shows, and when closed
// tasks are archived.
func (a *app) archiveMenu(c *ui.Context, b host.TaskBoard) {
	var action func()
	days := a.st.Setting("pref.task_archive_days")
	iconButton(c.Key("board-more"), iconMore, L("More")).Menu(func(m *ui.Menu) {
		if m.Item(L("Show Closed")).Checked(a.board.closed).Chosen() {
			action = func() { a.board.closed = !a.board.closed }
		}
		if m.Item(L("Show Archived (%d)", b.Archived)).Checked(a.board.stowed).Chosen() {
			action = func() { a.board.stowed = !a.board.stowed }
		}
		m.Separator()
		m.Item(L("Archive closed tasks quiet for")).Disabled(true)
		for _, d := range team.ArchiveDays {
			v, label := strconv.Itoa(d), L("%d days", d)
			if d == 0 {
				v, label = "never", L("Never archive")
			}
			chosen := days == v || days == "" && d == team.DefaultArchiveDays
			if m.Item(label).Checked(chosen).Chosen() {
				action = func() { a.do(a.st.SetSetting("pref.task_archive_days", v)) }
			}
		}
	})
	if action != nil {
		action()
	}
}

// tasksNav is the sidebar's way to the Tasks page, with how many tasks wait
// on the user. Chosen, it shows in the gray: only the pointer chooses it.
func (a *app) tasksNav(c *ui.Context) {
	t := c.Theme()
	n := len(a.taskBoard(false, false).NeedsYou)
	st := rowPlain
	if a.page == pageTasks {
		st = rowChosen
	}
	row := listRow(c.Key("nav-tasks"), st).Label(L("Tasks"))
	if n > 0 {
		row.Tooltip(L("%d waiting on you", n))
	}
	if row.Clicked() {
		a.page = pageTasks
		a.board.stale()
	}
	row.Children(func() {
		ui.Icon(c, iconListChecks).FontSize(iconSize).TextColor(t.TextMuted).Shrink(0)
		ui.Text(c, L("Tasks")).FontSize(13).SingleLine().Grow(1).MinWidth(0)
		if n > 0 {
			badge(c, fmt.Sprint(n)).Label(L("%d waiting on you", n))
		}
	})
}

// tasksPage is the Tasks page: a bar with the view and the filters over
// the list or the plan.
func (a *app) tasksPage(c *ui.Context) {
	t := c.Theme()
	b := a.taskBoard(a.board.closed, a.board.stowed)
	g := team.NewGraph(b.Tasks, b.Deps)
	bar := c.TitleBar()
	padL := float32(16)
	if !a.sidebarShown {
		padL = max(bar.Left+8, 16)
	}
	ui.Row(c).Height(titleBarHeight).Shrink(0).Padding(0, 12+bar.Right, 0, padL).Gap(6).AlignItems(ui.Center).DragWindow().Children(func() {
		if !a.sidebarShown {
			a.sidebarToggle(c)
			a.newMenu(c)
		}
		ui.Text(c, L("Tasks")).FontSize(13).FontWeight(600).SingleLine().Shrink(0)
		if n := len(b.NeedsYou); n > 0 {
			ui.Text(c, L("%d waiting on you", n)).FontSize(12).TextColor(pal(c).orange).SingleLine().Shrink(1).MinWidth(0)
		}
		ui.Spacer(c)
		for _, v := range []struct {
			label string
			plan  bool
		}{{L("List"), false}, {L("Plan"), true}} {
			kind := ghost
			if a.board.plan == v.plan {
				kind = secondary
			}
			if smallButton(c.Key("view-"+v.label), v.label, kind).Clicked() {
				a.board.plan = v.plan
			}
		}
		who := L("Everyone")
		if a.board.bot != "" {
			who = a.name(a.board.bot)
		}
		var pick func()
		pill(c.Key("who"), iconBot, who).Label(L("Done by: %s", who)).Menu(func(m *ui.Menu) {
			if m.Item(L("Everyone")).Checked(a.board.bot == "").Chosen() {
				pick = func() { a.board.bot = "" }
			}
			m.Separator()
			for _, bot := range a.bots {
				bot := bot
				if a.isCoordinator(bot) {
					continue // does no tasks
				}
				if m.Item(bot.Name).Checked(a.board.bot == bot.ID).Chosen() {
					pick = func() { a.board.bot = bot.ID }
				}
			}
		})
		if pick != nil {
			pick()
		}
		a.archiveMenu(c, b)
	})
	ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).MaxWidth(860).FillWidth().Margin(0, ui.Auto).Padding(8, 24, 32).Gap(18).Children(func() {
			if len(b.Tasks) == 0 {
				ui.Column(c).Padding(80, 0).Gap(12).AlignItems(ui.Center).Children(func() {
					iconTile(c, iconListChecks, 40)
					ui.Text(c, L("No tasks yet. Ask a bot in chat to take on something long as a task: it works on its own and reports back.")).
						FontSize(13).TextColor(t.TextMuted).MaxWidth(420).TextAlign(ui.Center)
				})
				return
			}
			if a.board.plan {
				a.planView(c, g, b)
			} else {
				a.listView(c, g, b)
			}
		})
	})
}

func (a *app) isCoordinator(b store.Bot) bool { return team.IsCoordinator(b) }

// shownTask reports whether the executor filter keeps a task: a stage is
// kept when any task under it is.
func (a *app) shownTask(g *team.Graph, k store.Task) bool {
	if a.board.bot == "" || k.BotID == a.board.bot {
		return true
	}
	for _, d := range g.Descendants(k.ID) {
		if d.BotID == a.board.bot {
			return true
		}
	}
	return false
}

// listView is the board by status, those that wait on the user first.
func (a *app) listView(c *ui.Context, g *team.Graph, b host.TaskBoard) {
	t := c.Theme()
	order := []string{store.TaskBlocked, store.TaskReview, store.TaskFailed, store.TaskRunning, store.TaskQueued, store.TaskBacklog, store.TaskDone, store.TaskCancelled}
	by := map[string][]store.Task{}
	for _, k := range b.Tasks { // newest first
		if a.shownTask(g, k) && a.board.shows(k) {
			by[k.Status] = append(by[k.Status], k)
		}
	}
	shown := 0
	for _, s := range order {
		ks := by[s]
		if len(ks) == 0 {
			continue
		}
		shown++
		ui.Column(c.Key("status-" + s)).Gap(2).Children(func() {
			ui.Row(c).Gap(6).AlignItems(ui.Center).Padding(0, 8, 4).Children(func() {
				ui.Text(c, taskStatusText(s)).FontSize(12).FontWeight(600).TextColor(t.TextMuted)
				badge(c, fmt.Sprint(len(ks)))
			})
			for _, k := range ks {
				a.boardRow(c, g, b, k, "")
			}
		})
	}
	if shown == 0 {
		ui.Text(c, L("No tasks match.")).FontSize(13).TextColor(t.TextMuted).Padding(24, 8)
	}
}

// planView is each stage laid out in steps, then the tasks that are part of
// no stage, in steps of their own.
func (a *app) planView(c *ui.Context, g *team.Graph, b host.TaskBoard) {
	t := c.Theme()
	here := map[string]bool{}
	for _, k := range b.Tasks {
		here[k.ID] = true
	}
	var stages, loose []store.Task
	for _, k := range g.All() { // oldest first
		if (k.Parent != "" && here[k.Parent]) || !a.shownTask(g, k) {
			continue
		}
		if g.HasChildren(k.ID) {
			stages = append(stages, k)
		} else if a.board.shows(k) {
			loose = append(loose, k)
		}
	}
	for _, s := range stages {
		s := s
		ui.Column(c.Key("stage-"+s.ID)).Gap(10).Padding(12).Radius(cardRadius).Border(1, pal(c).border).Children(func() {
			a.boardRow(c, g, b, s, "")
			a.planSteps(c, g, b, g.Children(s.ID))
		})
	}
	if len(loose) > 0 {
		ui.Column(c.Key("loose")).Gap(10).Children(func() {
			title := L("Not part of a stage")
			if len(stages) == 0 {
				title = L("Tasks")
			}
			ui.Text(c, title).FontSize(12).FontWeight(600).TextColor(t.TextMuted).Padding(0, 8)
			a.planSteps(c, g, b, loose)
		})
	}
	if len(stages) == 0 && len(loose) == 0 {
		ui.Text(c, L("No tasks match.")).FontSize(13).TextColor(t.TextMuted).Padding(24, 8)
	}
}

// planSteps lays tasks out in the steps they wait in: a step's tasks run side
// by side, and the longest chain through them is the critical path.
func (a *app) planSteps(c *ui.Context, g *team.Graph, b host.TaskBoard, ks []store.Task) {
	t := c.Theme()
	plan := g.PlanOf(ks)
	critical := map[string]bool{}
	if len(plan.Critical) > 1 {
		for _, id := range plan.Critical {
			critical[id] = true
		}
	}
	for i, step := range plan.Steps {
		title := L("Step %d", i+1)
		switch {
		case len(step) > 1:
			title += " · " + L("side by side")
		case i > 0:
			title += " · " + L("after step %d", i)
		}
		if len(plan.Steps) == 1 && len(step) > 1 {
			title = L("Side by side")
		}
		ui.Column(c.Key(fmt.Sprintf("step-%d", i))).Gap(2).Children(func() {
			if len(plan.Steps) > 1 || len(step) > 1 {
				ui.Text(c, title).FontSize(11).FontWeight(600).TextColor(t.TextMuted).Padding(0, 8, 2)
			}
			for _, k := range step {
				extra := ""
				if critical[k.ID] {
					extra = L("critical path")
				}
				a.boardRow(c, g, b, k, extra)
			}
		})
	}
}

// boardRow is a task on the board: its status, number and title, who does
// it and where it stands among the others. It opens the task's sheet.
func (a *app) boardRow(c *ui.Context, g *team.Graph, b host.TaskBoard, k store.Task, extra string) {
	t := c.Theme()
	row := ui.Row(c.Key("row-"+k.ID)).Height(44).Gap(10).AlignItems(ui.Center).Padding(0, 8).Radius(rowRadius).Label(k.Title)
	styleRow(row, t, rowPlain)
	if row.Clicked() {
		a.task = &taskSheet{open: true, id: k.ID}
	}
	row.Children(func() {
		a.taskIcon(c, k.Status)
		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			ui.Text(c, fmt.Sprintf("#%d %s", k.Num, k.Title)).FontSize(13).SingleLine().MinWidth(0)
			ui.Text(c, strings.Join(a.boardFacts(g, b, k, extra), " · ")).FontSize(11).TextColor(t.TextMuted).SingleLine().MinWidth(0)
		})
		ui.Text(c, stamp(time.Now(), time.UnixMilli(k.Updated))).FontSize(11).TextColor(t.TextMuted).SingleLine().Shrink(0)
	})
}

// boardFacts are the parts of a row's second line.
func (a *app) boardFacts(g *team.Graph, b host.TaskBoard, k store.Task, extra string) []string {
	facts := []string{taskStatusText(k.Status), a.name(k.BotID)}
	if k.Archived != 0 {
		facts = append(facts, L("archived"))
	}
	if p, ok := g.Task(k.Parent); ok && k.Parent != "" && !a.board.plan {
		facts = append(facts, L("part of #%d", p.Num))
	}
	if leaves := g.Leaves(k.ID); len(leaves) > 0 {
		ready, live := 0, 0
		for _, l := range leaves {
			if l.Status != store.TaskCancelled {
				live++
				if l.Status == store.TaskReview || l.Status == store.TaskDone {
					ready++
				}
			}
		}
		facts = append(facts, L("%d of %d ready", ready, live))
	}
	if w := b.Waiting[k.ID]; w != "" {
		facts = append(facts, w)
	} else if gt := g.Gate(k.ID); !gt.Open() && !store.Closed(k.Status) && k.Status != store.TaskRunning {
		facts = append(facts, gt.Why())
	}
	if extra != "" {
		facts = append(facts, extra)
	}
	return facts
}
