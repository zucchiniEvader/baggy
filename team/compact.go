package team

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/provider/catalog"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/tool"
)

// Compaction summarizes the older part of a chat when a request would grow
// past its share of the model's context window.
type Compaction struct {
	// Window is the model's context window; nil looks it up in the catalog.
	Window func(model string) int
	// Threshold is the share of the room a request may fill before it
	// compacts while the provider's prompt cache is likely warm (0.8 when
	// zero), and Cold the share once it has likely expired (none when
	// zero): a request after the cache expired pays for its whole context
	// anyway, so that is when a long one is cheapest to compact. Keep is
	// the share the newest messages kept verbatim may take (0.25 when zero).
	Threshold, Cold, Keep float64
	// CacheTTL is how long the provider keeps a prompt cached after a call
	// reads it (five minutes when zero).
	CacheTTL time.Duration
	// MaxTokens caps the room the shares are of: the window, or this when
	// it is smaller (none when zero). A model with a million-token window
	// would otherwise carry 800k tokens to every call before compacting,
	// and resend all of them after a pause.
	MaxTokens int
	// Policy, when set, gives Threshold, Cold, CacheTTL and MaxTokens at
	// each call instead, as preferences that change while the app runs.
	Policy func() Limits
	// NoFlush skips the memory flush that runs first.
	NoFlush bool
	// FlushTimeout bounds the flush (two minutes when zero).
	FlushTimeout time.Duration
}

const flushPrompt = "[Context is about to be compacted: the messages before %q will be replaced by a summary. " +
	"Save what is durable and not yet in your memory: facts with memory_update, events with memory_log. " +
	"Only those two tools run now; nothing you say reaches the chat. Reply DONE when you are finished.]"

const summarySystem = "You write the summary an assistant continues a conversation from, after its older messages are dropped. Write it for the assistant, in the second person."

const summaryPrompt = `Summarize the conversation in <transcript> so that the assistant can continue it without the original messages. Use these sections, leaving out any that would be empty:

## Goal
## Decisions and facts
## Work done (files, commands, results)
## Open items
## The user's preferences

Keep names, ids, paths, numbers and quotes the user insisted on exactly. If the transcript starts with an earlier summary, fold it in. At most 700 words.

<transcript>
%s
</transcript>`

func (c *Compaction) window(model string) int {
	if c.Window != nil {
		if w := c.Window(model); w > 0 {
			return w
		}
	}
	return catalog.Window(model)
}

// Limits are the preferences compaction reads at each call; see
// Compaction's fields of the same names.
type Limits struct {
	Threshold, Cold float64
	CacheTTL        time.Duration
	MaxTokens       int
}

func (c *Compaction) limits() Limits {
	if c.Policy != nil {
		return c.Policy()
	}
	return Limits{Threshold: c.Threshold, Cold: c.Cold, CacheTTL: c.CacheTTL, MaxTokens: c.MaxTokens}
}

// room is what the shares are of: the model's window, capped by max.
func room(window, max int) int {
	if max > 0 && max < window {
		return max
	}
	return window
}

func or(v, def float64) float64 {
	if v <= 0 {
		return def
	}
	return v
}

// compactor is the Compact hook of a turn.
// limit is the share of the window a request may fill, given how long
// ago the bot last called the model in the chat.
func (l Limits) limit(since time.Duration) float64 {
	threshold, cold, ttl := or(l.Threshold, 0.8), l.Cold, l.CacheTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	if cold > 0 && cold < threshold && since > ttl {
		return cold
	}
	return threshold
}

// lastCall is when the bot last called the model in the chat: its newest
// reply there.
func (t *Team) lastCall(chatID, botID string) time.Time {
	es, err := t.Store.Messages(chatID, 0)
	if err != nil {
		return time.Time{}
	}
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Author == botID && es[i].Msg.Role == agent.RoleAssistant {
			return time.UnixMilli(es[i].Created)
		}
	}
	return time.Time{}
}

func (t *Team) compactor(b store.Bot, chat store.Chat, model agent.Model, modelID, system string, tools []tool.Tool) func(context.Context, []agent.Message, bool) ([]agent.Message, bool) {
	c := t.Compaction
	last := t.lastCall(chat.ID, b.ID) // the calls of this turn follow on, the cache warm
	return func(ctx context.Context, msgs []agent.Message, force bool) ([]agent.Message, bool) {
		since := t.now().Sub(last)
		if last.IsZero() {
			since = 0 // a first call: nothing was cached to lose
		}
		last = t.now()
		lim := c.limits()
		window := c.window(modelID)
		space := room(window, lim.MaxTokens)
		if !force && requestTokens(system, tools, msgs) < int(lim.limit(since)*float64(space)) {
			return nil, false
		}
		k := cutPoint(msgs, int(or(c.Keep, 0.25)*float64(space)))
		if k <= 0 {
			return nil, false
		}
		keepID := msgs[k].ID
		if !c.NoFlush && t.Memory {
			t.flush(ctx, b, model, system, tools, msgs, oneLine(textOf(msgs[k]), 60))
		}
		summary, err := summarize(ctx, model, msgs[:k], window)
		if err != nil {
			t.emit(Event{Kind: EventError, ChatID: chat.ID, BotID: b.ID, Err: fmt.Errorf("compaction: %w", err)})
			return nil, false
		}
		m := agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Kind: KindCompaction,
			Parts: []agent.Part{{Kind: agent.PartText, Text: "[Summary of the conversation before this point]\n\n" + summary}}}
		e, err := t.Store.Append(chat.ID, b.ID, "", store.Meta{KeepID: keepID}, m)
		if err != nil {
			t.emit(Event{Kind: EventError, ChatID: chat.ID, BotID: b.ID, Err: err})
			return nil, false
		}
		t.emit(Event{Kind: EventEntry, ChatID: chat.ID, BotID: b.ID, Entry: &e})
		// What was kept now follows a summary, so its thinking, bound to the
		// messages before it on some models, goes.
		return append([]agent.Message{m}, withoutThinking(msgs[k:])...), true
	}
}

// requestTokens guesses what a call would send. A reply's usage already
// counts the system prompt and the tool schemas it went with, so they are
// added only to a guess with no usage to go on.
func requestTokens(system string, tools []tool.Tool, msgs []agent.Message) int {
	n := agent.EstimateTokens(msgs)
	for _, m := range msgs {
		if m.Role == agent.RoleAssistant && m.Usage.Context() > 0 {
			return n
		}
	}
	n += agent.TextTokens(system)
	for _, tl := range tools {
		n += agent.TextTokens(tl.Description()) + agent.TextTokens(string(tl.Schema()))
	}
	return n
}

// cutPoint is where the kept part starts: the oldest user message (not a
// tool result) whose tail fits keep tokens, so a call and its result are
// never parted. It is 0 when nothing can go.
func cutPoint(msgs []agent.Message, keep int) int {
	size, k := 0, 0
	for i := len(msgs) - 1; i > 0; i-- {
		size += agent.MessageTokens(msgs[i])
		if size > keep && k > 0 {
			break
		}
		if msgs[i].Role == agent.RoleUser && msgs[i].ID != "" && msgs[i].Kind != KindCompaction {
			k = i
		}
	}
	return k
}

// flush is the silent memory turn before a compaction: the same request
// with a prompt to save what is durable, only memory_update and memory_log
// allowed to run. What it says goes nowhere; a failure is ignored.
func (t *Team) flush(ctx context.Context, b store.Bot, model agent.Model, system string, tools []tool.Tool, msgs []agent.Message, keepStart string) {
	timeout := t.Compaction.FlushTimeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	prompt := agent.Message{Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: fmt.Sprintf(flushPrompt, keepStart)}}}
	agent.Run(ctx, model, append(append([]agent.Message(nil), msgs...), prompt), agent.Options{
		System: system,
		Tools:  tools,
		Hooks: agent.Hooks{BeforeToolCall: func(call agent.Part) *tool.Result {
			if call.Name == "memory_update" || call.Name == "memory_log" {
				return nil
			}
			return &tool.Result{Text: "Only memory_update and memory_log run now.", IsError: true}
		}},
	})
}

// summarize asks the model for a summary of msgs as a transcript in text,
// which any model reads whoever wrote it.
func summarize(ctx context.Context, model agent.Model, msgs []agent.Message, window int) (string, error) {
	text := fitTranscript(msgs, window*2) // about half the window in tokens

	req := agent.Message{Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: fmt.Sprintf(summaryPrompt, text)}}}
	reply := model.Call(ctx, summarySystem, []agent.Message{req}, nil, func(agent.Event) {})
	if reply.StopReason == agent.StopError || reply.StopReason == agent.StopAborted {
		if t := errorText(reply); t != "" {
			return "", errors.New(t)
		}
		return "", errors.New("the summary call failed")
	}
	s := strings.TrimSpace(textOf(reply))
	if s == "" {
		return "", errors.New("the summary is empty")
	}
	return s, nil
}

// fitTranscript is msgs as a transcript of at most max bytes. What does not
// fit goes from the start of the conversation, but an earlier summary
// leading it stays: it stands for everything before it, and losing it would
// lose all of that.
func fitTranscript(msgs []agent.Message, max int) string {
	head := ""
	if len(msgs) > 0 && msgs[0].Kind == KindCompaction {
		head, msgs = Transcript(msgs[:1]), msgs[1:]
	}
	rest := Transcript(msgs)
	budget := max - len(head)
	if budget < max/2 {
		budget = max / 2
	}
	if len(rest) > budget {
		cut := len(rest) - budget
		for cut < len(rest) && !utf8.RuneStart(rest[cut]) {
			cut++
		}
		rest = "[…]\n" + rest[cut:]
	}
	return head + rest
}

func errorText(m agent.Message) string {
	var b strings.Builder
	for _, p := range m.Parts {
		if p.Kind == agent.PartText && p.IsError {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// Transcript is msgs as plain text: who said what, tool calls and their
// results cut short.
func Transcript(msgs []agent.Message) string {
	var s strings.Builder
	for _, m := range msgs {
		switch m.Role {
		case agent.RoleUser:
			if m.Kind == KindCompaction {
				s.WriteString("Earlier summary:\n" + textOf(m) + "\n\n")
				continue
			}
			s.WriteString("User: " + textOf(m))
			for _, p := range m.Parts {
				if p.Kind == agent.PartImage {
					s.WriteString(" [image]")
				}
			}
			s.WriteString("\n\n")
		case agent.RoleAssistant:
			if t := strings.TrimSpace(textOf(m)); t != "" {
				s.WriteString("Assistant: " + t + "\n\n")
			}
			for _, p := range m.Parts {
				if p.Kind == agent.PartToolCall {
					s.WriteString("Assistant called " + p.Name + " " + clip(string(p.Args), 300) + "\n")
				}
			}
		case agent.RoleTool:
			for _, p := range m.Parts {
				if p.Kind == agent.PartToolResult {
					status := "result"
					if p.IsError {
						status = "error"
					}
					s.WriteString(p.Name + " " + status + ": " + clip(p.Text, 500) + "\n\n")
				}
			}
		}
	}
	return s.String()
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func withoutThinking(msgs []agent.Message) []agent.Message {
	out := make([]agent.Message, len(msgs))
	for i, m := range msgs {
		if m.Role == agent.RoleAssistant {
			var parts []agent.Part
			for _, p := range m.Parts {
				if p.Kind != agent.PartThinking {
					parts = append(parts, p)
				}
			}
			m.Parts = parts
		}
		out[i] = m
	}
	return out
}
