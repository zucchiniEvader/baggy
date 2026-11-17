package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/images"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/team"
)

// root is the window: the chats beside the chat shown, and the sheets.
func (a *app) root(c *ui.Context) {
	p := applyTheme(c)
	// On macOS the window shows the sidebar's material where nothing is
	// drawn; elsewhere the sidebar's color is drawn there.
	c.Root().Background(a.sidebarBg(c))
	a.shortcuts(c)
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		a.sidebarPane(c)
		a.sidebarResizer(c)
		ui.Column(c).Grow(1).MinWidth(0).Background(p.appBg).Children(func() { a.main(c) })
		if ch := a.chat(a.sel); ch != nil && a.page == "" {
			a.inspectorSlide(c, *ch)
		}
	})
	a.sheets(c)
}

func (a *app) main(c *ui.Context) {
	switch a.page {
	case pageTasks:
		a.tasksPage(c)
		return
	case pageRoutines:
		a.routinesPage(c)
		return
	}
	ch := a.chat(a.sel)
	if ch == nil {
		a.toolbar(c, nil)
		a.noChat(c)
		return
	}
	v := a.view(ch.ID)
	a.toolbar(c, ch)
	if !a.hasProvider() && len(v.rows) == 0 {
		a.setupView(c)
		return
	}
	if len(v.rows) == 0 && !a.busy[ch.ID] {
		a.welcome(c, *ch, v)
	} else {
		a.transcript(c, *ch, v)
	}
	a.approvalBar(c, *ch)
	a.composer(c, *ch, v)
}

// toolbar is the bar along the top of the chat, which drags the window.
func (a *app) toolbar(c *ui.Context, ch *store.Chat) {
	t := c.Theme()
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
		if ch == nil {
			ui.Spacer(c)
			return
		}
		ui.Text(c, a.title(*ch)).FontSize(13).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
		// The status is the first to go: whole, never as a lone "…".
		if s := a.status(*ch); s != "" {
			ui.Text(c, s).FontSize(12).TextColor(t.TextMuted).SingleLine().Shrink(1000).MinWidth(0)
		}
		ui.Spacer(c)
		if ch.Kind == store.DM {
			a.modelPill(c, ch.Owner)
		}
		a.tasksButton(c, *ch)
		tip := L("Show Info")
		if a.inspector {
			tip = L("Hide Info")
		}
		if iconButton(c, iconPanelRight, tip).Clicked() {
			a.inspector = !a.inspector
			a.layoutChanged()
		}
	})
}

// status is the line beside a chat's title: who is working, or a group's
// members.
func (a *app) status(ch store.Chat) string {
	if v := a.views[ch.ID]; v != nil && v.working != "" && a.busy[ch.ID] {
		if v.retrying != "" {
			return L("Retrying: %s", oneLine(v.retrying, 80))
		}
		return L("%s is working…", a.name(v.working))
	}
	if ch.Kind == store.Group {
		var names []string
		for _, id := range ch.Members {
			names = append(names, a.name(id))
		}
		if ch.Folder != "" {
			return ch.Folder + " · " + strings.Join(names, ", ")
		}
		return strings.Join(names, ", ")
	}
	return ""
}

// modelPill names the model a bot runs on and opens a menu of its
// provider's models.
func (a *app) modelPill(c *ui.Context, botID string) {
	b, ok := a.byID[botID]
	if !ok {
		return
	}
	cfg, err := teamConfig(a, b)
	if err != nil {
		return
	}
	var models []string
	if p, err := a.st.Provider(cfg.ID); err == nil {
		models = p.Models
	}
	var action func()
	pill(c, iconSparkle, cfg.Model).Label(L("Model: %s", cfg.Model)).Menu(func(m *ui.Menu) {
		for _, name := range models {
			if m.Item(name).Checked(name == cfg.Model).Chosen() && name != cfg.Model {
				name := name
				action = func() {
					b.Model = name
					a.do(a.st.UpdateBot(b))
				}
			}
		}
		if len(models) > 0 {
			m.Separator()
		}
		if m.Item(L("Edit Bot…")).Chosen() {
			action = func() { a.editBot(botID) }
		}
	})
	if action != nil {
		action()
	}
}

// noChat is the window without a chat: a mark, a line, and New Bot.
func (a *app) noChat(c *ui.Context) {
	ui.Column(c).Grow(1).Center().Gap(16).Children(func() {
		iconTile(c, iconBot, 40)
		ui.Text(c, L("No chat yet.")).FontSize(13).TextColor(c.Theme().TextMuted)
		if primaryButton(c.Key("first-bot"), L("New Bot…"), false).Clicked() {
			a.newFromTemplate()
		}
	})
}

// welcome is a chat with nothing in it yet: its bot, and a few things to
// try.
func (a *app) welcome(c *ui.Context, ch store.Chat, v *chatView) {
	t := c.Theme()
	p := pal(c)
	title, sub := a.title(ch), L("Write to the group. @Name asks a member first.")
	suggestions := []string{L("Introduce yourselves in one line each."), L("Plan a weekend trip together.")}
	if ch.Kind == store.DM {
		b := a.byID[ch.Owner]
		title, sub = L("Hi, I'm %s", b.Name), cmp.Or(templateSummary(b), firstLine(b.Description))
		suggestions = suggestionsFor(b)
	}
	ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).Grow(1).Center().Padding(48, 28).Children(func() {
			ui.Column(c).MaxWidth(420).FillWidth().Gap(16).AlignItems(ui.Center).Children(func() {
				a.chatAvatar(c, ch, 56, p.appBg)
				ui.Column(c).Gap(4).AlignItems(ui.Center).Children(func() {
					ui.Text(c, title).FontSize(17).Bold()
					if sub != "" {
						ui.Text(c, sub).FontSize(12).TextColor(t.TextMuted).TextAlign(ui.Center)
					}
				})
				ui.Column(c).FillWidth().Gap(1).Children(func() {
					for i, s := range suggestions {
						row := listRow(c.Key(i), rowPlain).Label(s)
						if row.Clicked() {
							v.draft = s
							a.send()
						}
						row.Children(func() {
							ui.Icon(c, iconSparkle).FontSize(12).TextColor(t.TextMuted).Shrink(0)
							ui.Text(c, s).FontSize(13).SingleLine().Grow(1).MinWidth(0)
						})
					}
				})
			})
		})
	})
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return oneLine(s, 100)
}

// shortThought is the length under which a reply's thinking goes unshown:
// a passing note is not worth a line of its own.
const shortThought = 160

// item is what one entry of the transcript list draws: a row, or a bot's
// turn, its steps folded over its reply.
type item struct {
	rows  []int // indexes into the view's rows
	first bool  // a bot's turn that starts after someone else: under its name
}

func items(rows []row) []item {
	var out []item
	bot := func(r row) bool { return r.kind == rowAssistant || r.kind == rowTool }
	for i := 0; i < len(rows); {
		if !bot(rows[i]) {
			out = append(out, item{rows: []int{i}})
			i++
			continue
		}
		first := true
		for k := i - 1; k >= 0; k-- {
			if rows[k].kind == rowNotice {
				continue
			}
			first = rows[k].kind == rowUser || rows[k].author != rows[i].author
			break
		}
		j := i
		for j < len(rows) && bot(rows[j]) && rows[j].author == rows[i].author && rows[j].turn == rows[i].turn {
			j++
		}
		idx := make([]int, 0, j-i)
		for k := i; k < j; k++ {
			idx = append(idx, k)
		}
		out = append(out, item{rows: idx, first: first})
		i = j
	}
	return out
}

func (a *app) transcript(c *ui.Context, ch store.Chat, v *chatView) {
	rows := v.rows
	its := items(rows)
	v.list.Key = func(i int) any {
		r := rows[its[i].rows[0]]
		if r.turn != "" && (r.kind == rowAssistant || r.kind == rowTool) {
			// A turn keeps its key as its streamed rows give way to the
			// stored ones, so the reply's view carries on.
			return "turn-" + r.turn
		}
		if r.seq != 0 {
			return fmt.Sprintf("%d-%d", r.seq, its[i].rows[0])
		}
		return fmt.Sprintf("live-%s-%d", r.turn, its[i].rows[0])
	}
	ui.List(c, &v.list, len(its), func(i int) {
		ui.Column(c).MaxWidth(contentWidth).FillWidth().Margin(0, ui.Auto).Padding(0, 28).Children(func() {
			it := its[i]
			r := rows[it.rows[0]]
			if r.kind != rowAssistant && r.kind != rowTool {
				a.drawRow(c, r)
				return
			}
			// A bot's turn: its name starts it, and its reply's time shows on
			// the right while the pointer is over it.
			reply := replyOf(rows, it.rows)
			col := ui.Column(c).Gap(8)
			hovered := col.Hovered()
			col.Children(func() {
				if it.first {
					ui.Row(c).Height(20).Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(c, a.name(r.author)).FontSize(12).FontWeight(600).TextColor(c.Theme().TextMuted).SingleLine().Shrink(1).MinWidth(0)
						ui.Spacer(c)
						if reply >= 0 && hovered {
							a.replyActions(c, rows[reply])
						}
					})
				}
				ui.Box(c).Children(func() {
					ui.Column(c).Gap(8).Children(func() {
						a.steps(c, ch, v, it.rows, reply)
						if reply >= 0 {
							a.replyBody(c, ch, v, rows[reply])
						}
					})
					if rr := rows[max(reply, 0)]; !it.first && hovered && reply >= 0 && (rr.at != 0 || rr.text != "") {
						ui.Row(c).Absolute().Top(0).Right(0).Gap(6).AlignItems(ui.Center).Padding(0, 0, 0, 8).Background(pal(c).appBg).Children(func() { a.replyActions(c, rr) })
					}
				})
			})
		})
	}).Grow(1).MinHeight(0).Padding(12, 0, 28).Gap(16).Children(func() {
		if a.busy[ch.ID] && v.working != "" && !v.shown(v.turn) {
			ui.Column(c).MaxWidth(contentWidth).FillWidth().Margin(0, ui.Auto).Padding(0, 28).Children(func() {
				thinking(c, L("%s is thinking…", a.name(v.working)))
			})
		}
	})
}

// shown reports whether a turn has a row yet, which says what it is doing.
func (v *chatView) shown(turn string) bool {
	for i := len(v.rows) - 1; i >= 0; i-- {
		if v.rows[i].turn == turn && turn != "" {
			return true
		}
	}
	return false
}

// replyOf is the row of a turn that is its reply: its last, when that is
// words, a failure or Stop; -1 while the turn has none (it is still at work,
// or ended on a tool).
func replyOf(rows []row, idx []int) int {
	last := idx[len(idx)-1]
	r := rows[last]
	if r.kind == rowAssistant && (strings.TrimSpace(r.text) != "" || r.failed || r.stopped) {
		return last
	}
	return -1
}

// thoughtShown reports whether a row's thinking is worth showing.
func (a *app) thoughtShown(r row) bool {
	return a.prefs.showThinking && len([]rune(strings.TrimSpace(r.thinking))) >= shortThought
}

// steps is how a turn came to its reply, closed under one line: while the
// turn runs, what it is doing now (thinking, a tool, a search); after, what
// it did. Opened, it holds the thinking, searches, words between tool calls
// and the tool cards. A call waiting for approval shows its card either way.
func (a *app) steps(c *ui.Context, ch store.Chat, v *chatView, idx []int, reply int) {
	t := c.Theme()
	p := pal(c)
	rows := v.rows
	first := rows[idx[0]]
	live := a.busy[ch.ID] && first.turn != "" && first.turn == v.turn
	var thought, words bool
	var tools, searches, failed int
	var pending []int
	for _, i := range idx {
		r := rows[i]
		switch r.kind {
		case rowAssistant:
			thought = thought || a.thoughtShown(r)
			searches += len(r.searches)
			if i != reply && strings.TrimSpace(r.text) != "" {
				words = true
			}
		case rowTool:
			tools++
			if r.failed {
				failed++
			}
			if r.pending {
				pending = append(pending, i)
			}
		}
	}
	// Working while there is no reply yet; once the reply streams, its
	// steps are done.
	working := live && reply < 0
	if !working && !thought && !words && tools == 0 && searches == 0 {
		return
	}
	key := "steps-" + first.turn
	if first.turn == "" {
		key = fmt.Sprintf("steps-%d", first.seq)
	}
	open := v.open[key]
	label, detail := L("Thinking…"), ""
	if working {
		label, detail = nowDoing(rows[idx[len(idx)-1]])
	} else {
		var parts []string
		if thought || tools == 0 && searches == 0 {
			parts = append(parts, L("Thought"))
		}
		if tools > 0 {
			parts = append(parts, plural(tools, L("1 tool call"), L("%d tool calls", tools)))
		}
		if searches > 0 {
			parts = append(parts, plural(searches, L("1 search"), L("%d searches", searches)))
		}
		label = strings.Join(parts, " · ")
	}
	ui.Column(c).Gap(6).Children(func() {
		head := ui.ButtonBase(c.Key(key)).Height(22).Gap(6).AlignItems(ui.Center).AlignSelf(ui.Start).MinWidth(0).Label(label).TextColor(t.TextMuted).FocusRing(false)
		if head.Clicked() {
			v.open[key] = !open
		}
		head.Children(func() {
			disclosure(c, open)
			switch {
			case working:
				ui.Spinner(c).Size(12, 12).Shrink(0)
			case tools > 0:
				ui.Icon(c, iconWrench).FontSize(12).Shrink(0)
			case searches > 0:
				ui.Icon(c, iconGlobe).FontSize(12).Shrink(0)
			default:
				ui.Icon(c, iconBrain).FontSize(12).Shrink(0)
			}
			ui.Text(c, label).FontSize(12).FontWeight(600).SingleLine().Shrink(0)
			if detail != "" {
				ui.Text(c, detail).Font(monoFont).FontSize(11).SingleLine().Shrink(1).MinWidth(0)
			}
			if failed > 0 && !working {
				ui.Icon(c, iconXCircle).FontSize(12).TextColor(p.redBar).Shrink(0)
			}
		})
		if !open {
			if len(pending) > 0 {
				a.toolGroup(c, ch, v, pending)
			}
			return
		}
		ui.Column(c).Margin(0, 0, 0, 5).Padding(0, 0, 0, 12).BorderWidth(0, 0, 0, 1).BorderColor(p.border).Gap(8).Children(func() {
			for k := 0; k < len(idx); {
				r := rows[idx[k]]
				if r.kind == rowTool {
					j := k
					for j < len(idx) && rows[idx[j]].kind == rowTool {
						j++
					}
					ui.Box(c.Key(idx[k])).Children(func() { a.toolGroup(c, ch, v, idx[k:j]) })
					k = j
					continue
				}
				ui.Column(c.Key(idx[k])).Gap(8).Children(func() {
					for _, s := range r.searches {
						a.searchLine(c, s)
					}
					if a.thoughtShown(r) {
						a.reasoning(c, v, r)
					}
					if idx[k] != reply && strings.TrimSpace(r.text) != "" {
						markdown(c, r.text, false)
					}
				})
				k++
			}
		})
	})
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// nowDoing is what a turn under way is doing, read from its last row: the
// tool running or waiting, the search, else thinking.
func nowDoing(r row) (label, detail string) {
	if r.kind == rowTool {
		switch {
		case r.pending:
			return L("Waiting for approval: %s", toolLabel(r.call.Name)), toolSummary(r.call)
		case r.result == nil:
			return toolLabel(r.call.Name), toolSummary(r.call)
		}
		return L("Thinking…"), ""
	}
	for i := len(r.searches) - 1; i >= 0; i-- {
		if !r.searches[i].done {
			return searchText(r.searches[i]), ""
		}
	}
	return L("Thinking…"), ""
}

func (a *app) drawRow(c *ui.Context, r row) {
	t := c.Theme()
	switch r.kind {
	case rowUser:
		col := ui.Column(c).AlignItems(ui.End).Gap(4).Padding(0, 0, 0, 80)
		hovered := col.Hovered()
		col.Children(func() {
			if r.from != "" {
				ui.Text(c, L("From %s, via message_bot", a.name(r.from))).FontSize(11).TextColor(t.TextMuted)
			}
			if r.quote != nil {
				quoteView(c, a.name(r.quote.Author), r.quote.Text)
			}
			if r.text != "" || r.images > 0 {
				ui.Row(c).AlignItems(ui.End).Children(func() {
					// The time stands left of the bubble, out of the flow, so
					// showing it moves nothing.
					ui.Box(c).Width(0).Shrink(0).Children(func() {
						if hovered && r.at != 0 {
							ui.Row(c).Absolute().Right(0).Bottom(8).Width(140).Justify(ui.End).Padding(0, 8, 0, 0).Children(func() { msgTime(c, r.at, true) })
						}
					})
					a.userBubble(c, r)
				})
			}
			if len(r.files) > 0 {
				ui.Column(c).Gap(6).AlignItems(ui.End).MinWidth(0).Children(func() {
					for _, f := range r.files {
						a.fileView(c, f)
					}
				})
			}
		})
	case rowNotice:
		ui.Text(c, r.text).Selectable().FontSize(11).TextColor(t.TextMuted).TextAlign(ui.Center).FillWidth()
	}
}

// replyBody is a turn's reply as it ends: its words, or what went wrong,
// and Stopped when Stop cut it off.
func (a *app) replyBody(c *ui.Context, ch store.Chat, v *chatView, r row) {
	col := ui.Column(c).Gap(8)
	a.rowMenu(col, r)
	col.Children(func() {
		switch {
		case r.failed:
			a.failedReply(c, ch, v, r)
		case strings.TrimSpace(r.text) != "":
			markdown(c, r.text, r.seq == 0)
		}
		if r.stopped {
			ui.Text(c, L("Stopped")).FontSize(12).TextColor(c.Theme().TextMuted)
		}
	})
}

// userBubble is the words of a user's message on a neutral bubble.
func (a *app) userBubble(c *ui.Context, r row) {
	t := c.Theme()
	bubble := ui.Column(c).Padding(8, 12).Radius(cardRadius).Background(pal(c).userBubble).Gap(4).MinWidth(0)
	a.rowMenu(bubble, r)
	bubble.Children(func() {
		if r.text != "" {
			ui.Text(c, r.text).FontSize(13).LineHeight(1.55).Selectable()
		}
		if r.images > 0 {
			ui.Row(c).Gap(6).AlignItems(ui.Center).TextColor(t.TextMuted).Children(func() {
				ui.Icon(c, iconPaperclip).FontSize(12)
				ui.Text(c, L("%d image(s) attached", r.images)).FontSize(12)
			})
		}
	})
}

// failedReply is a reply that failed: what went wrong in words a person
// reads, and what to do about it. Only the chat's last row offers Retry.
func (a *app) failedReply(c *ui.Context, ch store.Chat, v *chatView, r row) {
	text := r.text
	noModel := strings.Contains(text, team.ErrNoProvider.Error())
	if noModel {
		text = L("No model is set up yet. Add a provider in Settings, then retry.")
	}
	last := len(v.rows) > 0 && v.rows[len(v.rows)-1].seq == r.seq && r.seq != 0
	ui.Column(c).Gap(8).Children(func() {
		errorRow(c, text)
		if !last || a.busy[ch.ID] {
			return
		}
		ui.Row(c).Gap(6).Children(func() {
			if noModel || !a.hasProvider() {
				if smallButton(c.Key("open-settings"), L("Open Settings"), secondary).Clicked() {
					a.openSettings(paneModels)
				}
			}
			if smallButton(c.Key("retry"), L("Retry"), secondary).Disabled(!a.hasProvider()).Clicked() {
				a.do(a.rt.Continue(ch.ID))
			}
		})
	})
}

// errorRow says what went wrong in red words on a gray row, not a red block.
func errorRow(c *ui.Context, text string) {
	p := pal(c)
	ui.Row(c).Gap(8).Padding(8, 12).Radius(cardRadius).Background(p.pill).AlignItems(ui.Start).Children(func() {
		ui.Icon(c, iconAlert).FontSize(iconSize).TextColor(p.redBar).Shrink(0).Margin(2, 0, 0)
		ui.Text(c, text).FontSize(13).LineHeight(1.45).TextColor(p.red).Grow(1).MinWidth(0).Selectable()
	})
}

func (a *app) searchLine(c *ui.Context, s search) {
	t := c.Theme()
	color := t.TextMuted
	if s.err != "" {
		color = pal(c).red
	}
	ui.Row(c).Gap(6).AlignItems(ui.Center).TextColor(color).Children(func() {
		switch {
		case !s.done:
			ui.Spinner(c).Size(12, 12).Shrink(0)
		case s.tool == "web_fetch":
			ui.Icon(c, iconFile).FontSize(12).Shrink(0)
		default:
			ui.Icon(c, iconGlobe).FontSize(12).Shrink(0)
		}
		ui.Text(c, searchText(s)).FontSize(12).SingleLine().Shrink(1).MinWidth(0).Selectable()
	})
}

// reasoning is a reply's thinking, closed under a line that opens it.
func (a *app) reasoning(c *ui.Context, v *chatView, r row) {
	t := c.Theme()
	key := fmt.Sprintf("think-%d-%s", r.seq, r.turn)
	open := v.open[key]
	ui.Column(c).Gap(6).Children(func() {
		head := ui.ButtonBase(c.Key(key)).Height(22).Gap(6).AlignItems(ui.Center).AlignSelf(ui.Start).Label(L("Thinking")).TextColor(t.TextMuted).FocusRing(false)
		if head.Clicked() {
			v.open[key] = !open
		}
		head.Children(func() {
			disclosure(c, open)
			ui.Icon(c, iconBrain).FontSize(12)
			ui.Text(c, L("Thinking")).FontSize(12).FontWeight(600)
		})
		if open {
			ui.Box(c).Margin(0, 0, 0, 5).Padding(0, 0, 0, 12).BorderWidth(0, 0, 0, 1).BorderColor(pal(c).border).Children(func() {
				ui.Text(c, strings.TrimSpace(r.thinking)).FontSize(12).LineHeight(1.55).TextColor(t.TextMuted).Selectable()
			})
		}
	})
}

// rowMenu gives a message Reply, a reply Copy Text and Copy as Markdown,
// and the editing commands.
func (a *app) rowMenu(e ui.Element, r row) {
	var action func()
	e.Selectable().ContextMenu(func(m *ui.Menu) {
		if m.Item(L("Reply")).Disabled(r.seq == 0).Chosen() {
			action = func() { a.replyTo(r) }
		}
		if r.kind == rowAssistant && strings.TrimSpace(r.text) != "" && a.copyText != nil {
			m.Separator()
			if m.Item(L("Copy Text")).Chosen() {
				action = func() { a.copyReply(r, false) }
			}
			if m.Item(L("Copy as Markdown")).Chosen() {
				action = func() { a.copyReply(r, true) }
			}
		}
		m.Separator()
		m.EditItems()
	})
	if action != nil {
		action()
	}
}

// replyActions are what a reply shows while the pointer is over it: its
// time, and Copy and Copy as Markdown.
func (a *app) replyActions(c *ui.Context, r row) {
	msgTime(c, r.at, true)
	if strings.TrimSpace(r.text) == "" || a.copyText == nil || r.seq == 0 {
		return
	}
	a.copyButton(c, r, false, iconCopy, L("Copy Text"))
	a.copyButton(c, r, true, iconCode, L("Copy as Markdown"))
}

func (a *app) copyButton(c *ui.Context, r row, asMarkdown bool, svg *ui.SVG, label string) {
	done := a.copied == copiedKey(r, asMarkdown)
	tip := label
	if done {
		svg, tip = iconCheck, L("Copied")
	}
	b := ui.ButtonBase(c.Key(copiedKey(r, asMarkdown))).Size(20, 20).Radius(4).Center().Label(label).Tooltip(tip).FocusRing(false).Shrink(0)
	styleButton(b, c.Theme(), ghost, false)
	b.Children(func() {
		ic := ui.Icon(c, svg).FontSize(12)
		if done {
			ic.TextColor(pal(c).greenBar)
		}
	})
	if b.Clicked() {
		a.copyReply(r, asMarkdown)
	}
}

func quoteView(c *ui.Context, who, text string) {
	t := c.Theme()
	ui.Column(c).Padding(0, 0, 0, 10).BorderWidth(0, 0, 0, 2).BorderColor(pal(c).pill).MinWidth(0).Children(func() {
		ui.Text(c, who).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
		ui.Text(c, oneLine(text, 160)).FontSize(12).TextColor(t.TextMuted).SingleLine().MinWidth(0)
	})
}

// toolGroup is a card of a run of tool calls, each a line that opens on its
// arguments and result.
func (a *app) toolGroup(c *ui.Context, ch store.Chat, v *chatView, idx []int) {
	t := c.Theme()
	p := pal(c)
	ui.Column(c).Radius(cardRadius).Background(p.surface).Border(1, p.border).Padding(4).Gap(1).Clip().Children(func() {
		for _, i := range idx {
			r := v.rows[i]
			key := "tool-" + r.call.CallID
			ui.Column(c.Key(key)).Children(func() {
				open := v.open[key]
				line := listRow(c, rowPlain).Label(toolLabel(r.call.Name))
				if line.Clicked() {
					v.open[key] = !open
				}
				line.Children(func() {
					disclosure(c, open)
					ui.Icon(c, toolIcon(r.call.Name)).FontSize(iconSize).TextColor(t.TextMuted).Shrink(0)
					ui.Text(c, toolLabel(r.call.Name)).FontSize(13).Shrink(0)
					if s := toolSummary(r.call); s != "" {
						ui.Text(c, s).Font(monoFont).FontSize(11).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
					}
					ui.Spacer(c)
					switch {
					case r.pending:
						ui.Text(c, L("waiting for approval")).FontSize(11).TextColor(p.orange).Shrink(0)
					case r.result != nil && r.failed:
						ui.Icon(c, iconXCircle).FontSize(12).TextColor(p.redBar).Shrink(0)
					case r.result != nil:
						ui.Icon(c, iconCheck).FontSize(12).TextColor(p.greenBar).Shrink(0)
					case a.busy[ch.ID]:
						ui.Spinner(c).Size(12, 12).Shrink(0)
					default:
						ui.Icon(c, iconCircle).FontSize(12).TextColor(t.TextMuted).Shrink(0)
					}
				})
				live := ""
				if r.result == nil && !r.pending {
					if sess := a.sessionOf(ch.ID, r.call); sess != nil {
						live = lastLines(strings.TrimSpace(sess.Last), 8)
					} else if r.partial != "" {
						live = lastLines(r.partial, 8)
					}
				}
				if r.pending || open || live != "" {
					ui.Column(c).Padding(4, 8, 8, 26).Gap(6).Children(func() {
						if open {
							if code, ok := scriptOf(r.call); ok {
								ui.Text(c, L("Script")).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
								codeBlock(c, code)
							} else {
								ui.Text(c, L("Arguments")).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
								codeBlock(c, prettyJSON(r.call.Args))
							}
						}
						if live != "" {
							codeBlock(c, live)
						}
						if r.pending {
							a.approvalButtons(c, ch.ID, r.call.CallID)
						}
						if open && r.result != nil {
							ui.Text(c, L("Result")).FontSize(11).FontWeight(600).TextColor(t.TextMuted)
							codeBlock(c, tail(r.result.Text, 60))
						}
					})
				}
			})
		}
	})
}

// toolSummary is a call's arguments in a few words: the command, the path,
// the query.
func toolSummary(call agent.Part) string {
	if code, ok := scriptOf(call); ok {
		return oneLine(code, 120)
	}
	var a map[string]any
	if json.Unmarshal(call.Args, &a) != nil {
		return ""
	}
	for _, k := range []string{"command", "path", "pattern", "query", "bot", "text", "task", "run_id", "action", "name"} {
		if s, ok := a[k].(string); ok && s != "" {
			return oneLine(s, 120)
		}
	}
	return ""
}

func prettyJSON(raw json.RawMessage) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return string(raw)
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return string(raw)
	}
	return string(b)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// tail keeps the last n lines.
func tail(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	return fmt.Sprintf("… %d lines above\n%s", len(lines)-n, strings.Join(lines[len(lines)-n:], "\n"))
}

// scriptOf is a codemode call's script.
func scriptOf(call agent.Part) (string, bool) {
	if call.Name != "codemode" {
		return "", false
	}
	var a struct{ Code string }
	if json.Unmarshal(call.Args, &a) != nil || a.Code == "" {
		return "", false
	}
	return strings.TrimSpace(a.Code), true
}

// thumbSide is the longest side of an attached picture in the transcript.
const thumbSide = 240

// fileView is an attached file in the transcript: a picture's thumbnail,
// or a chip; a click opens the file.
func (a *app) fileView(c *ui.Context, f store.File) {
	var el ui.Element
	if b := a.thumb(f); b != nil {
		w, h := b.Size()
		k := min(1, float32(thumbSide)/float32(max(w, h)))
		el = ui.Box(c.Key(f.ID)).Size(float32(w)*k, float32(h)*k).Radius(cardRadius).Clip().Label(f.Name)
		el.Children(func() { ui.Image(c, b).Fill().Fit(ui.Cover) })
	} else {
		el = fileChip(c.Key(f.ID), f.Name, f.Size, nil)
	}
	el.Cursor(ui.CursorPointer).Tooltip(strings.TrimSpace(f.Name + "\n" + f.Note))
	path := a.st.FilePath(f)
	if el.Clicked() && a.openFolder != nil {
		a.openFolder(path)
	}
	el.ContextMenu(func(m *ui.Menu) {
		if m.Item(L("Open")).Chosen() && a.openFolder != nil {
			a.openFolder(path)
		}
		if m.Item(L("Show in Finder")).Chosen() && a.revealFile != nil {
			a.revealFile(path)
		}
	})
}

// thumb is an attached picture's thumbnail, made off the frame the first
// time it shows at twice its size, for a Retina screen; nil until then,
// and for a file that is not a picture.
func (a *app) thumb(f store.File) *ui.Bitmap {
	if !f.Image {
		return nil
	}
	return a.bitmap(a.st.FilePath(f), func(data []byte) (*ui.Bitmap, error) {
		img, err := images.Thumbnail(data, f.Name, 2*thumbSide)
		if err != nil {
			return nil, err
		}
		return ui.NewBitmap(img), nil
	})
}

// msgTime is when a message came, as the conversation shows it while the
// pointer is over it: the time today, else the day with it; the whole date
// in its tooltip.
func msgTime(c *ui.Context, at int64, shown bool) {
	if at == 0 || !shown {
		return
	}
	t := time.UnixMilli(at)
	ui.Text(c, clock(time.Now(), t)).FontSize(11).TextColor(c.Theme().TextMuted).SingleLine().Shrink(0).Tooltip(t.Format("2006-01-02 15:04:05"))
}

func clock(now, t time.Time) string {
	hm := t.Format("15:04")
	switch days := daysBetween(t, now); {
	case days <= 0:
		return hm
	case days == 1:
		return L("Yesterday") + " " + hm
	case t.Year() == now.Year():
		return fmt.Sprintf("%d/%d %s", t.Month(), t.Day(), hm)
	}
	return fmt.Sprintf("%d/%d/%d %s", t.Year(), t.Month(), t.Day(), hm)
}

// lastLines is the end of a text, at most n lines.
func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
