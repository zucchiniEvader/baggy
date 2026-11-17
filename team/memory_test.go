package team

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zucchiniEvader/baggy/agent"
	"github.com/zucchiniEvader/baggy/memory"
	"github.com/zucchiniEvader/baggy/store"
	"github.com/zucchiniEvader/baggy/tool"
)

// summarizing answers a summary request with "SUMMARY" and a flush with a
// memory_update, then DONE; anything else with reply.
type summarizing struct {
	reply   func(msgs []agent.Message) agent.Message
	systems []string
}

func (s *summarizing) Call(ctx context.Context, system string, msgs []agent.Message, tools []tool.Tool, emit func(agent.Event)) agent.Message {
	s.systems = append(s.systems, system)
	l := last(msgs)
	switch {
	case system == summarySystem:
		return agent.Message{Role: agent.RoleAssistant, StopReason: agent.StopEnd, Parts: []agent.Part{{Kind: agent.PartText, Text: "SUMMARY"}}}
	case strings.HasPrefix(l, "[Context is about to be compacted"):
		return agent.Message{Role: agent.RoleAssistant, StopReason: agent.StopToolUse, Parts: []agent.Part{
			{Kind: agent.PartToolCall, CallID: "m1", Name: "memory_update", Args: []byte(`{"op":"append","text":"the user likes tea"}`)},
			{Kind: agent.PartToolCall, CallID: "m2", Name: "shell", Args: []byte(`{}`)},
		}}
	case msgs[len(msgs)-1].Role == agent.RoleTool:
		return agent.Message{Role: agent.RoleAssistant, StopReason: agent.StopEnd, Parts: []agent.Part{{Kind: agent.PartText, Text: "DONE"}}}
	}
	m := s.reply(msgs)
	m.Role = agent.RoleAssistant
	m.StopReason = agent.StopEnd
	return m
}

func TestCompactionSummarizesAndKeeps(t *testing.T) {
	model := &summarizing{reply: func(msgs []agent.Message) agent.Message { return say("ok " + strings.Repeat("x", 400)) }}
	f := setup(t, model)
	f.team.Memory = true
	f.team.Compaction = &Compaction{Window: func(string) int { return 4000 }, Threshold: 0.5, Keep: 0.1}
	chef := f.bot(t, "Chef")
	dm, _ := f.st.DMOf(chef.ID)
	for i := 0; i < 8; i++ {
		f.team.Send(dm.ID, strings.Repeat("words ", 120), nil, nil)
		f.team.Wait()
	}
	es, _ := f.st.Messages(dm.ID, 0)
	var comp *store.Entry
	for i := range es {
		if es[i].Msg.Kind == KindCompaction {
			comp = &es[i]
		}
	}
	if comp == nil || comp.Meta.KeepID == "" || !strings.Contains(textOf(comp.Msg), "SUMMARY") {
		t.Fatalf("no compaction among %d entries", len(es))
	}
	bots, _ := f.st.Bots()
	p := Project(es, chef.ID, bots)
	if p[0].Kind != KindCompaction || p[1].ID != comp.Meta.KeepID || len(p) >= len(es) {
		t.Fatalf("projection: first %q, %d of %d", p[0].Kind, len(p), len(es))
	}
	// The flush saved a fact, and only memory tools ran during it.
	mem := memory.New(f.st.Workspace(chef.ID)).Read()
	if !strings.Contains(mem, "the user likes tea") {
		t.Fatalf("MEMORY.md: %q", mem)
	}
	// The memory is in the next turn's system prompt.
	f.team.Send(dm.ID, "hi", nil, nil)
	f.team.Wait()
	if s := model.systems[len(model.systems)-1]; !strings.Contains(s, "the user likes tea") || !strings.Contains(s, "## Your memory") {
		t.Fatalf("system prompt lacks memory:\n%s", s)
	}
}

func TestCutPointKeepsCallsWithResults(t *testing.T) {
	big := strings.Repeat("y", 400)
	msgs := []agent.Message{
		{ID: "u1", Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: big}}},
		{Role: agent.RoleAssistant, Parts: []agent.Part{{Kind: agent.PartToolCall, Name: "x"}}},
		{Role: agent.RoleTool, Parts: []agent.Part{{Kind: agent.PartToolResult, Text: big}}},
		{ID: "u2", Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: big}}},
		{Role: agent.RoleAssistant, Parts: []agent.Part{{Kind: agent.PartText, Text: big}}},
	}
	if k := cutPoint(msgs, 150); k != 3 {
		t.Fatalf("cut at %d", k)
	}
	if k := cutPoint(msgs[:1], 10); k != 0 {
		t.Fatalf("cut a lone message at %d", k)
	}
}

func TestRecallBriefAndDiary(t *testing.T) {
	now := time.Now()
	f := setup(t, script(func(bot string, msgs []agent.Message) agent.Message {
		if strings.Contains(lastUser(msgs), "hotel") {
			return say("Booked the Kyoto hotel in Gion.")
		}
		return say("noted")
	}))
	f.team.Memory = true
	f.team.Now = func() time.Time { return now }
	chef := f.bot(t, "Chef")
	scout := f.bot(t, "Scout")
	dm, _ := f.st.DMOf(chef.ID)
	f.team.Send(dm.ID, "book the hotel", nil, nil)
	f.team.Wait()
	g, _ := f.st.CreateGroup("Trip", "", []string{chef.ID, scout.ID})

	brief := f.team.brief(chef, g)
	if !strings.Contains(brief, "today") || !strings.Contains(brief, "your chat with the user") || !strings.Contains(brief, "Booked the Kyoto hotel") {
		t.Fatalf("brief: %q", brief)
	}
	if f.team.brief(chef, dm) != "" {
		t.Fatal("the brief names the chat it is for")
	}
	got := f.team.recall(chef, "kyoto hotel", 0)
	if !strings.Contains(got, "you: Booked the Kyoto hotel") || !strings.Contains(got, "memory/log/") {
		t.Fatalf("recall: %s", got)
	}
	if !strings.Contains(f.team.recall(chef, "kyoto", 1), "Kyoto") {
		t.Fatal("recall with days")
	}
}

func TestWhen(t *testing.T) {
	now := time.Date(2026, 10, 9, 15, 0, 0, 0, time.UTC)
	cases := map[string]time.Time{
		"24h": now.Add(-24 * time.Hour), "3d": now.AddDate(0, 0, -3), "today": time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC),
		"yesterday": time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), "2026-10-01": time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
	}
	for s, want := range cases {
		if got, err := When(s, now, false); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v %v", s, got, err)
		}
	}
	if got, _ := When("yesterday", now, true); got.Day() != 8 || got.Hour() != 23 {
		t.Errorf("end of yesterday %v", got)
	}
	if _, err := When("soon", now, false); err == nil {
		t.Error("soon read")
	}
}

func TestCompactionWaitsForTheCacheToExpire(t *testing.T) {
	c := (&Compaction{Threshold: 0.8, Cold: 0.4, CacheTTL: 5 * time.Minute}).limits()
	if c.limit(time.Minute) != 0.8 || c.limit(10*time.Minute) != 0.4 || (Limits{}).limit(time.Hour) != 0.8 {
		t.Fatal("limits")
	}
	// A chat at half the window (with the prompt and the tools, over 60%):
	// left alone while the cache is warm, compacted on the first call after
	// it expired.
	now := time.Now()
	model := &summarizing{reply: func(msgs []agent.Message) agent.Message { return say("ok") }}
	f := setup(t, model)
	f.team.Now = func() time.Time { return now }
	f.team.Compaction = &Compaction{Window: func(string) int { return 12000 }, Threshold: 0.8, Cold: 0.4, Keep: 0.1, NoFlush: true}
	a := f.bot(t, "A")
	dm, _ := f.st.DMOf(a.ID)
	for i := 0; i < 3; i++ { // about 2000 tokens each
		f.st.Append(dm.ID, store.User, "", store.Meta{}, agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: strings.Repeat("word ", 1600)}}})
		f.st.Append(dm.ID, a.ID, "t", store.Meta{}, say(strings.Repeat("ok ", 10)))
	}
	compacted := func() bool {
		es, _ := f.st.Messages(dm.ID, 0)
		for _, e := range es {
			if e.Msg.Kind == KindCompaction {
				return true
			}
		}
		return false
	}
	f.team.Send(dm.ID, "next", nil, nil) // the bot's last reply was just now
	f.team.Wait()
	if compacted() {
		t.Fatal("compacted with the cache warm")
	}
	now = now.Add(20 * time.Minute) // a coffee break
	f.team.Send(dm.ID, "back", nil, nil)
	f.team.Wait()
	if !compacted() {
		t.Fatal("not compacted after the cache expired")
	}
}

func TestRequestTokensCountsThePromptOnce(t *testing.T) {
	system := strings.Repeat("s", 4000) // 1000 tokens
	user := agent.Message{Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: strings.Repeat("u", 400)}}}
	if n := requestTokens(system, nil, []agent.Message{user}); n < 1100 {
		t.Fatalf("no usage: %d, the prompt not counted", n)
	}
	// The reply's usage already holds the prompt it was sent with.
	reply := agent.Message{Role: agent.RoleAssistant, Usage: agent.Usage{Input: 1200, Output: 10}}
	if n := requestTokens(system, nil, []agent.Message{user, reply, user}); n != 1210+agent.MessageTokens(user) {
		t.Fatalf("with usage: %d", n)
	}
}

func TestMaxTokensCapsTheWindow(t *testing.T) {
	// A million-token window, a chat of about 6000 tokens: under 80% of the
	// window by far, but over 80% of a 6000-token cap.
	model := &summarizing{reply: func(msgs []agent.Message) agent.Message { return say("ok") }}
	f := setup(t, model)
	limits := Limits{Threshold: 0.8, MaxTokens: 0}
	f.team.Compaction = &Compaction{Window: func(string) int { return 1000000 }, Keep: 0.1, NoFlush: true,
		Policy: func() Limits { return limits }}
	a := f.bot(t, "A")
	dm, _ := f.st.DMOf(a.ID)
	for i := 0; i < 3; i++ {
		f.st.Append(dm.ID, store.User, "", store.Meta{}, agent.Message{ID: store.NewID("msg"), Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: strings.Repeat("word ", 1600)}}})
		f.st.Append(dm.ID, a.ID, "t", store.Meta{}, say("ok"))
	}
	compactions := func() int {
		es, _ := f.st.Messages(dm.ID, 0)
		n := 0
		for _, e := range es {
			if e.Msg.Kind == KindCompaction {
				n++
			}
		}
		return n
	}
	f.team.Send(dm.ID, "next", nil, nil)
	f.team.Wait()
	if compactions() != 0 {
		t.Fatal("compacted under the window with no cap")
	}
	limits.MaxTokens = 6000
	f.team.Send(dm.ID, "again", nil, nil)
	f.team.Wait()
	if compactions() != 1 {
		t.Fatal("not compacted past the cap")
	}
}

func TestFitTranscriptKeepsTheEarlierSummary(t *testing.T) {
	summary := agent.Message{Role: agent.RoleUser, Kind: KindCompaction, Parts: []agent.Part{{Kind: agent.PartText, Text: "EARLIER NOTES"}}}
	msgs := []agent.Message{summary}
	for i := 0; i < 50; i++ {
		msgs = append(msgs, agent.Message{Role: agent.RoleUser, Parts: []agent.Part{{Kind: agent.PartText, Text: fmt.Sprintf("第 %d 条:%s", i, strings.Repeat("长", 100))}}})
	}
	got := fitTranscript(msgs, 4000)
	if !strings.HasPrefix(got, "Earlier summary:\nEARLIER NOTES") || !strings.Contains(got, "[…]") || !strings.Contains(got, "第 49 条") || strings.Contains(got, "第 0 条") {
		t.Fatalf("transcript: %.200q", got)
	}
	if len(got) > 4000+len("[…]\n") || !utf8.ValidString(got) {
		t.Fatalf("%d bytes, valid %v", len(got), utf8.ValidString(got))
	}
	if short := fitTranscript(msgs[:3], 4000); short != Transcript(msgs[:3]) {
		t.Fatal("a transcript that fits was cut")
	}
}
