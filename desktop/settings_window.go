package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/updater"
	"github.com/egoist/mygo/ui"
	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/provider"
	"github.com/zucchiniEvader/baggy/provider/connect"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/team"
)

// Settings is a window of its own, as macOS's System Settings: the panes
// in a sidebar on the left, the pane chosen on the right.

const (
	paneGeneral  = "general"
	paneModels   = "models"
	paneCommands = "commands"
	paneServers  = "servers"
	panePhone    = "phone"
	paneAbout    = "about"

	settingsNavWidth = 200
	providerListW    = 190
)

type settingsPane struct {
	id    string
	label func() string
	icon  func() *ui.SVG
}

var settingsPanes = []settingsPane{
	{paneGeneral, func() string { return L("General") }, func() *ui.SVG { return iconSettings }},
	{paneModels, func() string { return L("Models") }, func() *ui.SVG { return iconSparkle }},
	{paneCommands, func() string { return L("Commands") }, func() *ui.SVG { return iconShield }},
	{paneServers, func() string { return L("MCP Servers") }, func() *ui.SVG { return iconPlug }},
	{panePhone, func() string { return L("Phone") }, func() *ui.SVG { return iconPhone }},
	{paneAbout, func() string { return L("About") }, func() *ui.SVG { return iconInfo }},
}

// settingsState is the Settings window's state.
type settingsState struct {
	pane    string
	nav     listNav
	provSel string        // the provider whose page shows in Models: an id, "new", or "" for the list
	provHi  string        // the list's row the keys are on
	prov    *providerForm // its form
	provNav listNav
	srvSel  string      // the server whose page shows in MCP Servers: its name, "new", or "" for the list
	srvHi   string      // the list's row the keys are on
	srv     *serverForm // its form
	srvNav  listNav
	confirm *confirmation
	runtime *runtimeForm
}

// openSettings shows the Settings window, on a pane ("" keeps the one shown).
func (a *app) openSettings(pane string) {
	if pane != "" {
		a.set.pane = pane
	}
	if a.set.pane == "" {
		a.set.pane = paneGeneral
	}
	if a.showSettings != nil {
		a.showSettings()
		return
	}
	a.settings = true // without windows (tests): settingsRoot is drawn by hand
}

// settingsRoot is the Settings window.
func (a *app) settingsRoot(c *ui.Context) {
	p := applyTheme(c)
	if a.set.pane == "" {
		a.set.pane = paneGeneral
	}
	if c.Vibrancy() {
		c.Root().Background(ui.Transparent)
	} else {
		c.Root().Background(p.sidebar)
	}
	ui.Row(c).Fill().AlignItems(ui.Stretch).Children(func() {
		a.settingsNav(c)
		ui.Column(c).Grow(1).MinWidth(0).Background(p.appBg).Children(func() {
			title := ""
			for _, sp := range settingsPanes {
				if sp.id == a.set.pane {
					title = sp.label()
				}
			}
			detail := a.set.pane == paneModels && a.set.provSel != "" || a.set.pane == paneServers && a.set.srvSel != ""
			ui.Row(c).Height(titleBarHeight).Shrink(0).Padding(0, 16+c.TitleBar().Right, 0, 20).Gap(4).AlignItems(ui.Center).DragWindow().Children(func() {
				if detail {
					back := ui.ButtonBase(c.Key("back")).Height(compactHeight).Padding(0, 8, 0, 4).Gap(2).Radius(rowRadius).AlignItems(ui.Center).Label(L("Back to %s", title)).Tooltip(L("Back (Esc)")).Shrink(0)
					styleButton(back, c.Theme(), ghost, false)
					back.Children(func() {
						ui.Icon(c, iconChevronLeft).FontSize(iconSize)
						ui.Text(c, title).FontSize(13)
					})
					if back.Clicked() || c.Shortcut(0, ui.KeyEscape) || c.Shortcut(ui.Cmd, ui.KeyBracketLeft) {
						a.set.provSel, a.set.prov = "", nil
						a.set.srvSel, a.set.srv = "", nil
					}
					ui.Text(c, "/").FontSize(13).TextColor(c.Theme().TextMuted)
					name := L("New Provider")
					switch {
					case a.set.pane == paneServers && a.set.srv != nil && strings.TrimSpace(a.set.srv.name) != "":
						name = a.set.srv.name
					case a.set.pane == paneServers:
						name = L("New Server")
					case a.set.prov != nil && strings.TrimSpace(a.set.prov.name) != "":
						name = a.set.prov.name
					}
					ui.Text(c, name).FontSize(13).FontWeight(600).SingleLine().MinWidth(0).Padding(0, 0, 0, 4)
					return
				}
				ui.Text(c, title).FontSize(13).FontWeight(600).SingleLine().MinWidth(0)
			})
			switch a.set.pane {
			case paneModels:
				a.modelsPane(c)
			case paneServers:
				a.pluginsView(c)
			default:
				ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
					ui.Column(c).MaxWidth(620).FillWidth().Padding(4, 28, 28).Gap(6).Children(func() {
						switch a.set.pane {
						case paneGeneral:
							a.generalPane(c)
						case paneCommands:
							a.commandsPane(c)
						case panePhone:
							a.phonePane(c)
						case paneAbout:
							a.aboutPane(c)
						}
					})
				})
			}
		})
	})
	if f := a.set.confirm; f != nil {
		if ui.AlertDialog(c, &f.open, f.title, f.message, L("Cancel"), f.action) == 1 {
			f.run()
		}
		if !f.open {
			a.set.confirm = nil
		}
	}
	if a.redrawMain != nil {
		a.redrawMain() // what changed here shows there
	}
}

// settingsNav is the panes, as a list the keys move through.
func (a *app) settingsNav(c *ui.Context) {
	t := c.Theme()
	bar := c.TitleBar()
	ui.Column(c).Width(settingsNavWidth).Shrink(0).Children(func() {
		ui.Row(c).Height(titleBarHeight).Shrink(0).Padding(0, sidebarPad, 0, max(bar.Left+6, sidebarPad)).DragWindow()
		box := ui.Column(c.Key("panes")).Gap(1).Padding(0, sidebarPad).Focusable().FocusRing(false).Label(L("Settings")).Role(ui.RoleList)
		focused := box.FocusWithin()
		if !focused {
			a.set.nav.keyboard = false
		}
		chosen := 0
		for i, sp := range settingsPanes {
			if sp.id == a.set.pane {
				chosen = i
			}
		}
		a.set.nav.keys(box, chosen, len(settingsPanes), func(i int) { a.set.pane = settingsPanes[i].id })
		if a.set.nav.focus {
			box.Focus()
			a.set.nav.focus = false
		}
		box.Children(func() {
			for _, sp := range settingsPanes {
				sp := sp
				st := a.set.nav.state(sp.id == a.set.pane, focused)
				row := ui.Row(c.Key("pane-"+sp.id)).Height(rowHeight).Padding(0, 8).Gap(8).Radius(rowRadius).AlignItems(ui.Center).Label(sp.label()).Role(ui.RoleListItem)
				styleRow(row, t, st)
				if row.Pressed() || row.Clicked() {
					a.set.nav.keyboard, a.set.nav.focus = false, true
					a.set.pane = sp.id
				}
				row.Children(func() {
					ic := ui.Icon(c, sp.icon()).FontSize(iconSize).Shrink(0)
					if st != rowKeyboard {
						ic.TextColor(t.TextMuted)
					}
					ui.Text(c, sp.label()).FontSize(13).SingleLine().MinWidth(0)
				})
			}
		})
	})
}

// card is a pane's block of rows, a hairline between them.
func card(c *ui.Context, rows ...func()) {
	p := pal(c)
	ui.Column(c).Radius(cardRadius).Background(p.surface).Border(1, p.border).Clip().Children(func() {
		for i, r := range rows {
			row := ui.Column(c.Key(i))
			if i > 0 {
				row.BorderWidth(1, 0, 0, 0).BorderColor(p.border)
			}
			row.Children(r)
		}
	})
}

// settingRow is one setting: its title and a muted line on the left, its
// control on the right, as macOS's settings.
func settingRow(c *ui.Context, title, desc string, control func()) {
	ui.Row(c).Padding(10, 14).Gap(16).AlignItems(ui.Center).MinHeight(44).Children(func() {
		ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(c, title).FontSize(13)
			if desc != "" {
				ui.Text(c, desc).FontSize(11).LineHeight(1.4).TextColor(c.Theme().TextMuted)
			}
		})
		ui.Row(c).Shrink(0).AlignItems(ui.Center).Children(control)
	})
}

// switchRow is a setting turned on and off; it reports a change.
func switchRow(c *ui.Context, title, desc string, on *bool) bool {
	changed := false
	settingRow(c, title, desc, func() { changed = ui.Switch(c, on).Label(title).Changed() })
	return changed
}

func (a *app) generalPane(c *ui.Context) {
	pr := a.prefs
	changed := false
	sectionTitle(c, L("Language"))
	card(c, func() {
		settingRow(c, L("Language"), L("The language of the app; bots answer in the language you write in."), func() {
			labels := make([]string, len(languages))
			for i, l := range languages {
				labels[i] = languageLabel(l)
			}
			choice := languageLabel(pr.language)
			popup(c, &choice, labels).Width(180)
			for i, l := range labels {
				if l == choice && languages[i] != pr.language {
					pr.language = languages[i]
					changed = true
					if a.onLanguage != nil {
						defer a.onLanguage()
					}
				}
			}
		})
	})
	sectionTitle(c, L("Conversation"))
	card(c, func() {
		changed = switchRow(c, L("Show thinking"), L("A reply's longer thinking, closed under a line that opens it."), &pr.showThinking) || changed
	})
	sectionTitle(c, L("Window"))
	card(c, func() {
		changed = switchRow(c, L("Keep running when closed"), L("Bots keep working; the tray icon opens the window again."), &pr.keepRunning) || changed
	})
	a.runtimeSection(c)
	if changed {
		pr.save()
		a.applyPrefs()
	}
}

func (a *app) commandsPane(c *ui.Context) {
	t := c.Theme()
	pr := a.prefs
	sectionTitle(c, L("Before a command runs"))
	card(c, func() {
		settingRow(c, L("Commands"), L("Before a shell command or a plugin action that changes something: run it, ask every time, or let the bot's model review it and ask only when in doubt. Always Allow keeps an exact command."), func() {
			choice := modeLabel(pr.commands)
			popup(c, &choice, modeLabels()).Width(180)
			if m := modeOf(choice); m != pr.commands {
				pr.commands = m
				pr.save()
				a.applyPrefs()
			}
		})
	})
	sectionTitle(c, L("Always allowed"))
	rules := a.approvals.rules()
	ui.Column(c).Radius(cardRadius).Background(pal(c).surface).Border(1, pal(c).border).Padding(4).Gap(1).Children(func() {
		if len(rules) == 0 {
			ui.Text(c, L("Nothing yet: Always Allow on a waiting command adds it here.")).FontSize(12).TextColor(t.TextMuted).Padding(8, 10)
		}
		for _, r := range rules {
			r := r
			kind, what, _ := strings.Cut(r, ":")
			ui.Row(c.Key("rule-"+r)).Height(rowHeight).Padding(0, 4, 0, 8).Gap(8).Radius(rowRadius).AlignItems(ui.Center).Children(func() {
				svg := iconTerminal
				if kind == "tool" {
					svg = iconPlug
				}
				ui.Icon(c, svg).FontSize(iconSize).TextColor(t.TextMuted).Shrink(0)
				ui.Text(c, what).Font(monoFont).FontSize(12).SingleLine().Grow(1).MinWidth(0)
				if iconButton(c.Key("remove-"+r), iconClose, L("Remove")).Clicked() {
					a.approvals.removeRule(r)
				}
			})
		}
	})
}

func (a *app) aboutPane(c *ui.Context) {
	t := c.Theme()
	ui.Column(c).Gap(12).AlignItems(ui.Center).Padding(24, 0).Children(func() {
		if b := appBitmap(); b != nil {
			ui.Image(c, b).Size(96, 96).Label("Baggy")
		} else {
			iconTile(c, iconBot, 48)
		}
		ui.Column(c).Gap(4).AlignItems(ui.Center).Children(func() {
			ui.Text(c, "Baggy").FontSize(17).Bold()
			ui.Text(c, L("A desktop assistant with group chat.")).FontSize(12).TextColor(t.TextMuted)
			if a.version != "" {
				ui.Text(c, L("Version %s", a.version)).FontSize(12).TextColor(t.TextMuted)
			}
		})
	})
	if a.checkUpdates != nil {
		sectionTitle(c, L("Updates"))
		card(c, func() {
			settingRow(c, L("Check for updates"), L("Once a day, in the background; a new version asks before it installs."), func() {
				if ui.Switch(c, a.autoUpdates).Label(L("Check for updates")).Changed() {
					updater.SetAutomaticChecks(*a.autoUpdates)
				}
			})
		}, func() {
			settingRow(c, L("Check now"), "", func() {
				if smallButton(c.Key("check-updates"), L("Check for Updates…"), secondary).Clicked() {
					a.checkUpdates()
				}
			})
		})
	}
	sectionTitle(c, L("Data"))
	card(c, func() {
		settingRow(c, tilde(a.st.Dir()), L("The chats, bots and settings (baggy.db), the attached files, and mcp.json."), func() {
			if a.openFolder != nil {
				if smallButton(c.Key("show-data"), L("Show Folder"), secondary).Clicked() {
					a.openFolder(a.st.Dir())
				}
			}
		})
	}, func() {
		settingRow(c, tilde(a.st.Workspaces()), L("The bots' workspaces, one folder each: their files and memory."), func() {
			if a.openFolder != nil {
				if smallButton(c.Key("show-workspaces"), L("Show Folder"), secondary).Clicked() {
					a.openFolder(a.st.Workspaces())
				}
			}
		})
	})
}

// tilde is a path with the home folder as ~.
func tilde(p string) string {
	if home, err := os.UserHomeDir(); err == nil {
		if rest, ok := strings.CutPrefix(p, home); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			return "~" + rest
		}
	}
	return p
}

// ---- Models: the providers, a list and the one chosen ----

// apiShort is a protocol in a word, for the list.
func apiShort(id string) string {
	switch id {
	case connect.Chat:
		return "Chat Completions"
	case connect.Responses:
		return "Responses"
	}
	return "Anthropic"
}

// modelsPane is the providers as a list, or one of them as a page of its
// own, as macOS's settings drill into a network or an account.
func (a *app) modelsPane(c *ui.Context) {
	ps, _ := a.st.Providers()
	def := a.st.Setting(team.SettingDefaultProvider)
	if def == "" && len(ps) > 0 {
		def = ps[0].ID
	}
	var chosen *store.Provider
	for i := range ps {
		if ps[i].ID == a.set.provSel {
			chosen = &ps[i]
		}
	}
	switch {
	case a.set.provSel == "new":
		if a.set.prov == nil || a.set.prov.id != "" {
			a.set.prov = &providerForm{api: apiLabels[0], web: true}
		}
	case chosen == nil:
		a.set.provSel, a.set.prov = "", nil
	case a.set.prov == nil || a.set.prov.id != chosen.ID:
		a.set.prov = formOf(*chosen)
	}
	if a.set.prov == nil {
		a.providerList(c, ps, def)
		return
	}
	f := a.set.prov
	ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).MaxWidth(620).FillWidth().Margin(0, ui.Auto).Padding(4, 28, 16).Children(func() {
			a.providerDetail(c, f, chosen, def)
		})
	})
	ui.Column(c).Shrink(0).BorderWidth(1, 0, 0, 0).BorderColor(pal(c).border).Children(func() {
		ui.Column(c).MaxWidth(620).FillWidth().Margin(0, ui.Auto).Padding(0, 28, 12).Children(func() {
			a.providerActions(c, f, chosen)
		})
	})
}

// providerList is the Models pane's first page: every provider as a row
// that opens it.
func (a *app) providerList(c *ui.Context, ps []store.Provider, def string) {
	t := c.Theme()
	p := pal(c)
	ui.Scroll(c).Grow(1).MinHeight(0).Children(func() {
		ui.Column(c).MaxWidth(620).FillWidth().Margin(0, ui.Auto).Padding(4, 28, 28).Gap(6).Children(func() {
			ui.Text(c, L("The services your bots think with. A bot that names none runs on the default.")).FontSize(12).LineHeight(1.5).TextColor(t.TextMuted).Padding(0, 0, 8)
			if len(ps) == 0 {
				ui.Column(c).Radius(cardRadius).Background(p.surface).Border(1, p.border).Padding(32, 16).Gap(12).AlignItems(ui.Center).Children(func() {
					iconTile(c, iconSparkle, 40)
					ui.Text(c, L("Add a provider to give your bots a model.")).FontSize(12).TextColor(t.TextMuted)
					if smallButton(c.Key("first-provider"), L("Add Provider…"), primary).Clicked() {
						a.set.provSel = "new"
					}
				})
				a.contextSettings(c)
				return
			}
			box := ui.Column(c.Key("providers")).Radius(cardRadius).Background(p.surface).Border(1, p.border).Clip().
				Focusable().FocusRing(false).Label(L("Providers")).Role(ui.RoleList)
			focused := box.FocusWithin()
			if !focused {
				a.set.provNav.keyboard = false
			}
			at := -1
			for i, pr := range ps {
				if pr.ID == a.set.provHi {
					at = i
				}
			}
			a.set.provNav.keys(box, at, len(ps), func(i int) { a.set.provHi = ps[i].ID })
			if box.Shortcut(0, ui.KeyEnter) && a.set.provHi != "" {
				a.set.provSel = a.set.provHi
			}
			if a.set.provNav.focus {
				box.Focus()
				a.set.provNav.focus = false
			}
			var action func()
			box.Children(func() {
				for i, pr := range ps {
					pr := pr
					st := a.set.provNav.state(pr.ID == a.set.provHi && focused && a.set.provNav.keyboard, focused)
					row := ui.Row(c.Key("prov-"+pr.ID)).Height(52).Padding(0, 12, 0, 12).Gap(12).AlignItems(ui.Center).Label(pr.Name).Role(ui.RoleListItem)
					if i > 0 {
						row.BorderWidth(1, 0, 0, 0).BorderColor(p.border)
					}
					styleRow(row, t, st)
					if row.Clicked() {
						a.set.provHi = pr.ID
						action = func() { a.set.provSel = pr.ID }
					}
					row.ContextMenu(func(m *ui.Menu) {
						if m.Item(L("Edit…")).Chosen() {
							action = func() { a.set.provSel = pr.ID }
						}
						if m.Item(L("Make Default")).Disabled(pr.ID == def).Chosen() {
							action = func() { a.st.SetSetting(team.SettingDefaultProvider, pr.ID) }
						}
						m.Separator()
						if m.Item(L("Delete")).Chosen() {
							action = func() { a.askDeleteProvider(pr) }
						}
					})
					row.Children(func() {
						iconTile(c, iconPlug, 30)
						ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Row(c).Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Text(c, pr.Name).FontSize(13).FontWeight(600).SingleLine().Shrink(1).MinWidth(0)
								if pr.ID == def {
									tag(c, L("Default"))
								}
							})
							line := apiLabel(pr.API)
							if len(pr.Models) > 0 {
								line = strings.Join(pr.Models, ", ") + " · " + line
							}
							sub := t.TextMuted
							if st == rowKeyboard {
								sub = t.AccentText
							}
							ui.Text(c, line).FontSize(11).TextColor(sub).SingleLine().MinWidth(0)
						})
						ic := ui.Icon(c, iconChevronRight).FontSize(12).Shrink(0)
						if st != rowKeyboard {
							ic.TextColor(t.TextMuted)
						}
					})
				}
			})
			if action != nil {
				action()
			}
			ui.Row(c).Justify(ui.End).Padding(6, 0, 0).Children(func() {
				if smallButton(c.Key("add-provider"), L("Add Provider…"), secondary).Clicked() {
					a.set.provSel = "new"
				}
			})
			a.contextSettings(c)
		})
	})
}

var (
	warmShares = []float64{0.5, 0.6, 0.7, 0.8, 0.9}
	coldShares = []float64{0, 0.3, 0.4, 0.5, 0.6}
	cacheTTLs  = []time.Duration{5 * time.Minute, time.Hour, 24 * time.Hour}
	maxRooms   = []int{64000, 128000, 200000, 400000, 0}
)

func roomLabel(n int) string {
	if n == 0 {
		return L("The whole window")
	}
	return L("%dk tokens", n/1000)
}

func shareLabel(v float64) string {
	if v == 0 {
		return L("Never")
	}
	return L("At %d%% of the window", int(v*100+0.5))
}

func ttlLabel(d time.Duration) string {
	switch d {
	case time.Hour:
		return L("1 hour")
	case 24 * time.Hour:
		return L("1 day")
	}
	return L("5 minutes")
}

// choose is a popup over values, by their labels; it reports a change.
func choose[T comparable](c *ui.Context, v *T, values []T, label func(T) string) bool {
	labels := make([]string, len(values))
	for i, x := range values {
		labels[i] = label(x)
	}
	cur := label(*v)
	popup(c, &cur, labels).Width(200)
	for i, l := range labels {
		if l == cur && values[i] != *v {
			*v = values[i]
			return true
		}
	}
	return false
}

// contextSettings is when long chats are summarized: early once the
// provider's cache has expired, late while it is warm.
func (a *app) contextSettings(c *ui.Context) {
	pr := a.prefs
	changed := false
	sectionTitle(c, L("Context"))
	ui.Text(c, L("A long chat is summarized to keep requests small. While the provider's cache is warm, a long context costs little; once it has expired, the next request pays for all of it, so that is when to summarize sooner.")).FontSize(12).LineHeight(1.5).TextColor(c.Theme().TextMuted).Padding(0, 0, 6)
	card(c,
		func() {
			settingRow(c, L("While the cache is warm"), L("Summarize when a request fills this much of the model's window."), func() {
				changed = choose(c, &pr.compactWarm, warmShares, shareLabel) || changed
			})
		},
		func() {
			settingRow(c, L("Once the cache has expired"), L("Summarize sooner, on the first request after a pause."), func() {
				changed = choose(c, &pr.compactCold, coldShares, shareLabel) || changed
			})
		},
		func() {
			settingRow(c, L("The cache lasts"), L("Anthropic keeps it 5 minutes (or an hour, paid); OpenAI about 5 to 10; DeepSeek for hours."), func() {
				changed = choose(c, &pr.cacheTTL, cacheTTLs, ttlLabel) || changed
			})
		},
		func() {
			settingRow(c, L("At most"), L("A larger window counts as this much: a million-token model need not resend a million tokens."), func() {
				changed = choose(c, &pr.contextMax, maxRooms, roomLabel) || changed
			})
		},
	)
	if changed {
		pr.save()
		a.applyPrefs()
	}
}

func (a *app) askDeleteProvider(pr store.Provider) {
	a.set.confirm = &confirmation{open: true, title: L("Delete %s?", pr.Name), message: L("Bots on it move to the default provider."), action: L("Delete"), run: func() {
		a.do(a.st.DeleteProvider(pr.ID))
		if a.st.Setting(team.SettingDefaultProvider) == pr.ID {
			a.st.SetSetting(team.SettingDefaultProvider, "")
		}
		a.set.provSel, a.set.prov = "", nil
	}}
}

// tag is a word in a gray capsule, as Default.
func tag(c *ui.Context, text string) ui.Element {
	p := pal(c)
	return ui.Text(c, text).FontSize(10).FontWeight(600).TextColor(p.muted).Padding(1, 6).Radius(8).Background(p.pill).Shrink(0)
}

func formOf(p store.Provider) *providerForm {
	return &providerForm{id: p.ID, name: p.Name, api: apiLabel(p.API), base: p.BaseURL, key: p.APIKey,
		models: strings.Join(p.Models, ", "), replay: p.Options["replay_reasoning"], encrypted: p.Options["encrypted_reasoning"], web: p.Options["web_search"]}
}

// dirty reports whether the form differs from what is stored.
func (f *providerForm) dirty(stored *store.Provider) bool {
	if stored == nil {
		return true
	}
	s := formOf(*stored)
	return f.name != s.name || f.api != s.api || f.base != s.base || f.key != s.key || f.models != s.models ||
		f.replay != s.replay || f.encrypted != s.encrypted || f.web != s.web
}

// fieldRow is a setting whose control is a field: its title in a narrow
// column on the left, the field taking the rest, a muted line under it.
func fieldRow(c *ui.Context, title, desc string, field func()) {
	ui.Row(c).Padding(10, 14).Gap(12).AlignItems(ui.Start).MinHeight(44).Children(func() {
		ui.Text(c, title).FontSize(13).Width(120).Shrink(0).Margin(6, 0, 0)
		ui.Column(c).Grow(1).MinWidth(0).Gap(4).Children(func() {
			field()
			if desc != "" {
				ui.Text(c, desc).FontSize(11).LineHeight(1.35).TextColor(c.Theme().TextMuted)
			}
		})
	})
}

// providerDetail is the chosen provider: who it is, then its connection,
// models and features, edited in place.
func (a *app) providerDetail(c *ui.Context, f *providerForm, stored *store.Provider, def string) {
	t := c.Theme()
	ui.Column(c).Gap(6).Children(func() {
		ui.Row(c).Gap(12).AlignItems(ui.Center).Padding(0, 0, 6).Children(func() {
			iconTile(c, iconPlug, 36)
			ui.Column(c).Grow(1).MinWidth(0).Gap(2).Children(func() {
				name := f.name
				if strings.TrimSpace(name) == "" {
					name = L("New Provider")
				}
				ui.Text(c, name).FontSize(15).Bold().SingleLine().MinWidth(0)
				ui.Text(c, apiLabel(apiID(f.api))).FontSize(12).TextColor(t.TextMuted).SingleLine().MinWidth(0)
			})
			if f.id != "" {
				if f.id == def {
					tag(c, L("Default"))
				} else if smallButton(c.Key("make-default"), L("Make Default"), secondary).Clicked() {
					a.st.SetSetting(team.SettingDefaultProvider, f.id)
				}
			}
		})
		sectionTitle(c, L("Connection"))
		card(c,
			func() { fieldRow(c, L("Name"), "", func() { textField(c.Key("p-name"+f.id), &f.name, "DeepSeek") }) },
			func() { fieldRow(c, L("Protocol"), "", func() { popup(c, &f.api, apiLabels) }) },
			func() {
				fieldRow(c, L("Base URL"), L("Empty is the vendor's own."), func() {
					textField(c.Key("p-base"+f.id), &f.base, "https://api.deepseek.com/anthropic")
				})
			},
			func() {
				fieldRow(c, L("API key"), L("Kept on this computer only."), func() {
					fieldBox(c.Key("p-keybox"+f.id), func(box ui.Element) {
						in := fieldInput(c.Key("p-key"+f.id), box, &f.key, "sk-…")
						if !f.showKey {
							in.Password()
						}
						tip := L("Show key")
						svg := iconEye
						if f.showKey {
							tip, svg = L("Hide key"), iconEyeOff
						}
						eye := ui.ButtonBase(c.Key("p-eye"+f.id)).Size(20, 20).Radius(4).Center().Label(tip).Tooltip(tip).FocusRing(false)
						styleButton(eye, t, ghost, false)
						eye.Children(func() { ui.Icon(c, svg).FontSize(12) })
						if eye.Clicked() {
							f.showKey = !f.showKey
						}
					})
				})
			},
		)
		sectionTitle(c, L("Models"))
		card(c, func() {
			fieldRow(c, L("Models"), L("Comma separated; the first is the default."), func() {
				textField(c.Key("p-models"+f.id), &f.models, "deepseek-flash, deepseek-v4-pro")
			})
		}, func() { a.modelList(c, f) })
		var rows []func()
		if apiID(f.api) != connect.Chat {
			rows = append(rows, func() {
				switchRow(c, L("Web search"), L("The server searches the web for the bot (and reads pages, on Anthropic)."), &f.web)
			})
		}
		if apiID(f.api) == connect.Chat {
			rows = append(rows, func() {
				switchRow(c, L("Send reasoning back"), L("As reasoning_content, which DeepSeek's thinking mode takes."), &f.replay)
			})
		}
		if apiID(f.api) == connect.Responses {
			rows = append(rows, func() {
				switchRow(c, L("Encrypted reasoning"), L("Keeps reasoning across tool calls on OpenAI's API."), &f.encrypted)
			})
		}
		sectionTitle(c, L("Features"))
		card(c, rows...)
		if f.err != "" {
			ui.Box(c).Padding(8, 0, 0).Children(func() { errorRow(c, f.err) })
		}
	})
}

// providerActions are the form's buttons, kept in view under it.
func (a *app) providerActions(c *ui.Context, f *providerForm, stored *store.Provider) {
	t := c.Theme()
	dirty := f.dirty(stored)
	ui.Row(c).Shrink(0).Gap(8).AlignItems(ui.Center).Padding(12, 0, 0).Children(func() {
		if f.id != "" && stored != nil {
			if smallButton(c.Key("p-delete"), L("Delete"), danger).Clicked() {
				a.askDeleteProvider(*stored)
			}
		}
		label := L("Test Connection")
		if f.checking {
			label = L("Testing…")
		}
		if smallButton(c.Key("p-test"+f.id), label, secondary).Clicked() && !f.checking {
			a.testProvider(f)
		}
		switch {
		case f.checking:
			ui.Spinner(c).Size(12, 12)
		case f.check != "" && f.checkOK:
			ui.Icon(c, iconCheck).FontSize(12).TextColor(pal(c).greenBar).Shrink(0)
			ui.Text(c, f.check).FontSize(12).TextColor(pal(c).green).SingleLine().Shrink(1).MinWidth(0)
		case f.check != "":
			ui.Icon(c, iconXCircle).FontSize(12).TextColor(pal(c).redBar).Shrink(0)
			ui.Text(c, f.check).FontSize(12).TextColor(pal(c).red).SingleLine().Shrink(1).MinWidth(0).Tooltip(f.check)
		}
		ui.Spacer(c)
		if f.id == "" {
			if button(c, L("Cancel")).Clicked() {
				a.set.provSel, a.set.prov = "", nil
			}
			if primaryButton(c.Key("p-save"), L("Create"), strings.TrimSpace(f.name) == "").Clicked() && a.saveProvider(f) {
				a.set.provSel, a.set.provHi = f.id, f.id
				a.reload()
			}
			return
		}
		if !dirty {
			ui.Text(c, L("Saved")).FontSize(12).TextColor(t.TextMuted)
			return
		}
		if button(c, L("Revert")).Clicked() && stored != nil {
			a.set.prov = formOf(*stored)
		}
		if primaryButton(c.Key("p-save"), L("Save"), false).Clicked() && a.saveProvider(f) {
			a.reload()
		}
	})
}

// testProvider sends the form's provider one short request, in the
// background, and shows how it went.
func (a *app) testProvider(f *providerForm) {
	cfg := connect.Config{API: apiID(f.api), ID: f.id, BaseURL: strings.TrimSpace(f.base), APIKey: strings.TrimSpace(f.key)}
	for _, m := range strings.Split(f.models, ",") {
		if m = strings.TrimSpace(m); m != "" {
			cfg.Model = m
			break
		}
	}
	if cfg.Model == "" {
		f.check, f.checkOK = L("Name a model first."), false
		return
	}
	f.checking, f.check = true, ""
	redraw := a.redrawSettings
	go func() {
		ok, msg := checkProvider(cfg)
		post := a.post
		post(func() {
			f.checking, f.checkOK, f.check = false, ok, msg
			if redraw != nil {
				redraw()
			}
		})
	}()
}

// listSig is what a model list depends on.
func (f *providerForm) listSig() string {
	return apiID(f.api) + "\x00" + strings.TrimSpace(f.base) + "\x00" + strings.TrimSpace(f.key)
}

// modelList is the models the server lists, to check the ones to use. A
// new provider's list comes once its URL or key rests for a moment; Load
// from Server asks again.
func (a *app) modelList(c *ui.Context, f *providerForm) {
	t := c.Theme()
	if sig := f.listSig(); f.id == "" && !f.listing && sig != f.listedFor && (strings.TrimSpace(f.key) != "" || strings.TrimSpace(f.base) != "") {
		switch {
		case sig != f.pendingFor:
			f.pendingFor, f.editedAt = sig, time.Now()
			if post, redraw := a.post, a.redrawSettings; post != nil && redraw != nil {
				time.AfterFunc(listRest+50*time.Millisecond, func() { post(redraw) })
			}
		case time.Since(f.editedAt) >= listRest:
			a.loadModels(f)
		}
	}
	ui.Column(c).Padding(10, 14).Gap(8).Children(func() {
		ui.Row(c).Gap(8).AlignItems(ui.Center).Children(func() {
			label := L("Load from Server")
			if f.listed != nil {
				label = L("Reload")
			}
			if smallButton(c.Key("p-list"+f.id), label, secondary).Clicked() && !f.listing {
				a.loadModels(f)
			}
			switch {
			case f.listing:
				ui.Spinner(c).Size(12, 12)
			case f.listErr != "":
				ui.Text(c, f.listErr).FontSize(12).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0).Tooltip(f.listErr)
			case f.listed != nil:
				ui.Text(c, L("%d models; check the ones to use.", len(f.listed))).FontSize(12).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
			}
		})
		if len(f.listed) > 10 {
			focus := false
			searchField(c.Key("p-filter"+f.id), &f.listQuery, L("Filter models"), &focus)
		}
		if len(f.listed) == 0 {
			return
		}
		chosen := modelsOf(f.models)
		q := strings.ToLower(strings.TrimSpace(f.listQuery))
		ui.Scroll(c).MaxHeight(264).Children(func() {
			ui.Column(c).Gap(1).FocusGroup(ui.Vertical).Children(func() {
				for _, m := range f.listed {
					if q != "" && !strings.Contains(strings.ToLower(m.ID+" "+m.Name), q) {
						continue
					}
					on := slices.Contains(chosen, m.ID)
					row := listRow(c.Key("m-"+m.ID), rowPlain).Label(m.ID).Role(ui.RoleCheckBox).Checked(on)
					if row.Clicked() {
						f.models = toggleModel(f.models, m.ID)
					}
					row.Children(func() {
						ui.Text(c, m.ID).FontSize(13).SingleLine().Shrink(0).MaxWidth(280)
						if m.Name != "" {
							ui.Text(c, m.Name).FontSize(12).TextColor(t.TextMuted).SingleLine().Shrink(1).MinWidth(0)
						}
						ui.Spacer(c)
						if m.Images {
							ui.Icon(c, iconImage).FontSize(11).TextColor(t.TextMuted).Shrink(0).Tooltip(L("Takes images"))
						}
						if m.Window > 0 {
							ui.Text(c, windowText(m.Window)).FontSize(11).TextColor(t.TextMuted).Shrink(0).Tooltip(L("Context window"))
						}
						ic := ui.Icon(c, iconCheck).FontSize(iconSize).Shrink(0)
						if !on {
							ic.TextColor(ui.Transparent) // keeps the column
						}
					})
				}
			})
		})
	})
}

// listRest is how long a typed URL or key rests before its list is asked.
const listRest = 800 * time.Millisecond

// loadModels asks the form's server for its models, in the background.
func (a *app) loadModels(f *providerForm) {
	api, base, key := apiID(f.api), strings.TrimSpace(f.base), strings.TrimSpace(f.key)
	f.listing, f.listErr, f.listedFor, f.pendingFor = true, "", f.listSig(), f.listSig()
	redraw := a.redrawSettings
	go func() {
		ms, err := connect.ListModels(context.Background(), api, base, key)
		a.post(func() {
			f.listing, f.listed = false, ms
			switch {
			case errors.Is(err, connect.ErrKey):
				f.listErr = L("The server refused the API key.")
			case errors.Is(err, connect.ErrNoList):
				f.listErr = L("This server does not list its models: type them in.")
			case err != nil:
				f.listErr = oneLine(err.Error(), 160)
			case len(ms) == 0:
				f.listErr = L("The server lists no chat models.")
			}
			if err == nil && len(ms) > 0 && len(modelsOf(f.models)) == 0 {
				f.models = ms[0].ID // the first is a start
			}
			if redraw != nil {
				redraw()
			}
		})
	}()
}

// modelsOf is a comma-separated list of models.
func modelsOf(s string) []string {
	var out []string
	for _, m := range strings.Split(s, ",") {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return out
}

// toggleModel checks or unchecks a model in a comma-separated list, a
// checked one going last.
func toggleModel(list, id string) string {
	ms := modelsOf(list)
	if i := slices.Index(ms, id); i >= 0 {
		ms = slices.Delete(ms, i, i+1)
	} else {
		ms = append(ms, id)
	}
	return strings.Join(ms, ", ")
}

// windowText is a context window as "128K" or "1M".
func windowText(n int) string {
	switch {
	case n >= 1000000 && n%1000000 < 50000:
		return fmt.Sprintf("%dM", (n+500000)/1000000)
	case n >= 1000000:
		return fmt.Sprintf("%.1fM", float64(n)/1000000)
	case n >= 1000:
		return fmt.Sprintf("%dK", (n+500)/1000)
	}
	return fmt.Sprint(n)
}

// mcpTemplatePath writes an mcp.json to start from when there is none.
func ensureMCP(path string) {
	if _, err := os.Stat(path); err != nil {
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(mcpTemplate), 0o644)
	}
}

// checkProvider asks a model for a word, 30 seconds at most.
func checkProvider(cfg connect.Config) (bool, string) {
	p, err := connect.New(cfg)
	if err != nil {
		return false, err.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m := provider.Model{Provider: p, MaxTokens: 16}
	reply := m.Call(ctx, "", []agent.Message{{Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: "Reply with OK."}}}}, nil, func(agent.Event) {})
	if reply.StopReason == agent.StopError || reply.StopReason == agent.StopAborted {
		why := errorText(reply)
		if why == "" {
			why = L("No answer.")
		}
		return false, oneLine(why, 160)
	}
	return true, L("Connected: %s answered.", cfg.Model)
}
