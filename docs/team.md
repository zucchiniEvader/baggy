# Team

`team.Team` runs every chat of a store: a DM's turns, a group's room exchange, and the tools bots use on each other. A UI calls `Send`/`SendMessage` and `Stop` and observes `team.Event`s; the store holds the result.

```go
tm := &team.Team{
	Store: st,
	Model: team.Models(st, connect.FromEnv("claude-sonnet-5-5")), // bot → agent.Model through the stored providers
	Tools: func(b store.Bot, ws string) []tool.Tool { return []tool.Tool{tool.Shell{Dir: ws}, ...} },
	Emit:  func(e team.Event) { ... },
}
tm.Send(chatID, "plan the launch", mentions, replyTo)
```

`Model` resolves a bot through `team.Config`: its provider, else the `default_provider` setting, else the first stored one, else the fallback config when it has a key; its model, else the provider's first. Optional fields: `Routing` has a group's owner pick who answers (below), `Memory` turns on every bot's memory (`memory.md`), `Compaction` summarizes a chat's older part before a request outgrows the model's window (below), `Retry` is each turn's `agent.Retry`, `Now` is the clock, and `Approve` runs before each tool call with the bot and chat and may block it (the host's approvals, docs/remote.md).

## Runs and events

A chat at work has one run. A message delivered to an idle chat is stored and starts a run in a goroutine; deciding to stop and leaving the run map happen under one lock, so a message arriving at that moment is either taken or starts a new run. `Stop` cancels the run's context at once. `Continue(chat)` runs a chat again from its transcript with no new message, a retry after a failed reply (which providers leave out). A bot with no provider to run on fails with `ErrNoProvider`. `Busy` and `Wait` report on runs.

| Event | Means |
| --- | --- |
| `run_start`, `run_end` | the chat started or stopped working; `Since` on `run_start` is the newest message before the run |
| `turn` | `BotID` begins a turn (`Turn` is its id) |
| `agent` | a streamed `agent.Event` of that turn |
| `entry` | `Entry` was stored |
| `removed` | `Entry` was taken out (a pass) |
| `pass` | `BotID` passed |
| `changed` | bots or chats changed (`create_bot`, `hand_off`) |
| `delegation` | a delegation of `BotID`'s in the chat started, moved on or ended (`Delegations`) |
| `task` | a task that came from the chat, done by `BotID`, changed: its status, a run, its timeline (`tasks.md`) |
| `error` | `Err` |

Every message a turn produces is stored on its `message_end`, with the turn id; a failed model resolution is stored as an error reply.

## DM

Its bot answers. A message sent while it works goes to the run's steering queue and reaches the bot at its next model call; it is stored when the loop injects it (with its author and meta kept by message id), and one that arrives after the last read starts the next turn. `Interrupt(chat)` after a send cuts the bot's step short so it reads the message at once.

## Working folder

A bot's tools (files, search, shell, terminal sessions, routine checks) run in `Store.WorkDir(bot)`: its `Workdir`, a folder of the user's such as a project (`~` is the home folder), else its own workspace. Its memory and the files attached to its chats stay in its workspace either way. The store refuses a working folder that is not a full path or not a folder.

A group can have a project folder (`Chat.Folder`, `Store.SetGroupFolder`, refused on the same terms, after `../eta`'s projects): then every member's tools run there in that group (`Store.ChatDir(bot, chat)`, used by turns, delegation and Review), whatever its own working folder, the group's prompt says so, and a task whose chat is the group (made there, or taken on from an assignment given there) works there unless told otherwise. Without one, each member works in its own folder as before.

## Attachments

`SendFiles(chat, text, files, mentions, reply)` sends a message with files (each at most `MaxFile`, 50 MB). The store keeps each one's bytes at `attachments/<file id>/<name>` in its folder (`Store.SaveFile`, the name stripped of folders) and lists it in `Meta.Files` with its size and media type. Each bot that reads the chat (a DM's bot, a group's members) gets a copy at the same path in its own workspace, never in a working folder of the user's (`Store.Place`), at once and again before each of its turns, so a bot added later or a copy that failed is made then, and a relative path the bot reads opens it. A picture (PNG, JPEG, GIF, WebP, or HEIC) also goes in the message as an image part, made one a model takes by `images.Fit`: turned upright by its EXIF orientation, scaled down to fit 2000×2000, kept under 5 MB (as PNG for a PNG or GIF, else JPEG), a HEIC converted with the Mac's `sips`. What it changed, or why the file could not be one, is the file's `Note`. The message the store keeps is what the user wrote; the bots read a line per file after the text, `[Attached file: attachments/<id>/report.pdf (1.2 MB, application/pdf)]` (for a bot with a working folder of its own, the store's copy by its full path, `File.Path`), an image's ending `; attached below as an image, scaled down from 4032×3024 to 2000×1500`. A file sent to a busy DM reaches the bot with those lines through the steering queue and is stored without them.

## Group: the room

After `../lorca/docs/architecture/bots.md`. A user message offers every member a turn, one at a time: `TurnOrder` puts the members it mentions first (in the order mentioned), then the author of the message it replies to, then the rest in chat order. A turn gets the transcript plus a cue that is not stored: the round, how many messages are new to the member, and "reply, or answer PASS alone". A reply `IsPass` (PASS, any case, stray punctuation) is taken out of the chat: the whole turn when it did nothing else, only the final reply when it ran tools first. A round with a reply is followed by another, offered only to members that heard something new since their last turn; the exchange ends after a silent round or after `MaxRounds` (four), the last cued as winding down.

With `Routing` on (the desktop's), a round does not offer every member a turn. The members the message names (its mentions and the author it replies to, in round 1) take theirs first; then `Route` asks the owner's model, in one call with no tools, which of the rest (in later rounds, those that heard something new) the newest messages call for: the members with their first description line, the group's description and the last 16 messages as `[Name]: text`, answered as JSON `{"bots": [...]}` (ids or names) in speaking order, none when the talk is settled. Only those it picks are offered a turn, and they may still pass. A single candidate is offered its turn without a call; an answer that does not read offers all of them, as without routing. A note from outside that names a bot (a delegation's report, a `message_bot` answer) mentions it, so it goes first. A user message arriving meanwhile is stored at once, and the room yields after the current turn; a new room starts with its mentions first.

## What a bot sees

`Project(entries, bot, bots)` is the chat from the newest `compaction` entry on: the bot's own messages as they are; the user's as user messages, the first `@Name` of each mention followed by `(id …)` and a reply prefixed `[Replying to your message: "…"]` (or `their earlier message`, or `Scout's message`), and a line per attached file after the text (see Attachments); a `message_bot` delivery as `[Message from Chef (id …) via message_bot; your reply goes back to it by itself]`; other bots' replies as user messages `[Name]: text`, without their tool calls, results, or failed turns.

`SystemPrompt` is the bot's description, then who and where it is (its id and working folder, and its own folder with its memory when that is another), the chat (a DM, or the group's members in turn order with "you" and "owner", its description, its project folder, and how the room works), the user's other bots with their first description line, and when to use `create_bot`. It changes only when those do, so the provider's prompt cache holds.

An app built on the team frames its bots its own way with `Team.Prompt`, which stands in for `SystemPrompt` (commands, routines, plugins and memory follow it as before), and gives a bot a narrow set of tools with `Team.Allow`, which keeps a tool in a turn only when it says yes, the team's own tools and codemode included; the routines prompt goes with the `routines` tool.

## Notes from outside

`Notify(chat, text)` hands a chat an event of the app's (a message from someone who is not the user, a change elsewhere): a user message from `store.System`, which the bot reads as it is and which starts the chat's work as a user message does; a DM at work takes it at its next model call, a group at work starts over after the turn. `Notice(chat, text)` stores a note for the user that no bot reads and that starts nothing, as the routines' notices.

## Compaction

With `Team.Compaction` set, every model call of a turn goes through `agent.Options.Compact`. It estimates the request (`requestTokens`: `agent.EstimateTokens` of the messages, plus the system prompt and tool schemas only when no reply's usage is there to go on, since a reply's usage already counts them) against the room: the model's window (`Compaction.Window`, else the catalog's, else 128k), capped by `MaxTokens` when that is smaller (none when zero; the desktop's default 200k, so a million-token model does not carry 800k tokens to every call, or resend them all after a pause). Every share below is of the room. The share it may fill depends on the provider's prompt cache: while the bot's last call in the chat is within `CacheTTL` (five minutes by default), the cache is likely warm and a long context costs little, so the limit is `Threshold` (0.8); past it, the next request pays for its whole context anyway, so the limit is `Cold` when set (the desktop's default 0.4), which is when a long chat is cheapest to summarize. The calls of one turn follow each other within seconds, so a turn is never cut short by the lower limit; the first request after a pause is. `Policy`, when set, gives the four as `Limits` at each call (the desktop's preferences). Under the limit nothing happens. Over it:

1. The cut: the oldest user message, made by the user or from a stored entry (it has an id; never a tool result), such that what follows fits `Keep` (0.25) of the window. A tool call and its result are never parted. Nothing to cut, nothing happens.
2. The memory flush, with `Memory` on and `NoFlush` off: a silent turn over the same request (same system prompt and tools, so the prompt cache serves it) plus a prompt naming where the kept part starts and asking to save what is durable; `BeforeToolCall` refuses every tool but `memory_update` and `memory_log`, nothing it says is stored, and a failure or `FlushTimeout` (two minutes) goes on to the summary.
3. The summary: one call (`summarySystem`, no tools) over the cut part as a plain-text `Transcript` of at most twice the window in bytes (`fitTranscript`: what does not fit goes from the start, after the earlier summary that leads it, which stays), whoever wrote it (so thinking and seals from any model never matter), asking for Goal, Decisions and facts, Work done, Open items and the user's preferences, folding in an earlier summary.
4. It is stored as a user message of `Kind: "compaction"` whose `Meta.KeepID` is the cut message's id, and the call goes on with the summary and the kept messages, their thinking dropped (it was bound to what came before). A model's "prompt is too long" forces this past the threshold (`force`).

`Project` then starts every bot's view of the chat at the newest summary, followed by the entries from the kept one on (`ProjectedID`: a message's own id, or `seq-N` for one made up for another bot's words), older summaries left out. A summary in a group serves every member. `go run` of a six-message DM against DeepSeek with a 6000-token window compacted once, flushed two facts to `MEMORY.md`, and answered a question about the cut part from the summary.

## Memory in turns

With `Memory` on, a turn gets `MemoryTools` (`memory_update`, `memory_log`, `recall`) and the bot's `memory.Prompt()` after its system prompt; after the transcript, the **recent-work brief**: the newest thing the bot said in each of its other chats over two days, newest first, at most ten lines and about 350 tokens (`- today 09:05 · your chat with the user · you said: "…"`), kept out of the system prompt so the cache holds. Each finished turn adds a diary line (`in group "Trip" · said "…" · used shell, read_file`); a pass with no tools adds none. `recall(query, days)` searches the memory files, the diary, and every chat the bot is in for messages holding every word, newest first, at most 20, naming the chat and the speaker.

## Claude Code

With `ClaudeCode` set (a `claudecode.Manager`), a bot with `Bot.ClaudeCode` on gets `claude_code`, `claude_code_status` and `claude_code_stop` and a Claude Code section in its system prompt; a run's end wakes the bot with its report, and Claude Code's requests to use a tool go through `Approve` as calls named `claude_code:<tool>`: see `claude-code.md`.

## Tasks

Every turn has the `tasks` tool and a Tasks section in its system prompt: work of many steps, long, or for the user to review goes into a task, done on its own in a session of its own and reported back into the chat: see `tasks.md`.

## Routines

`StartRoutines` runs the bots' scheduled tasks in their DMs, and every turn has the `routines` tool and a Routines section in its system prompt: see `routines.md`.

## Commands

With `Terminals` set, a turn's shell commands run in terminal sessions (`shell`, `shell_input`, `shell_output`), Stop ends the chat's commands but those in the background, and `WakeOnExit` tells a bot when a background command ends by itself: see `terminal.md`. `Project` gives the bot such a note from `store.System` as it is.

## Plugins

With `Plugins` (an `mcp.Manager`) or `Codemode` set, every turn has the `codemode` tool and a Plugins section in its system prompt: see `plugins.md`.

## Team tools

- `message_bot(bot, text)`: by id or a name only one bot has; delivers into that bot's DM, where it answers. It refuses the bot itself and a member of the current group (talk there). Each delivery carries `Hops`, one more than the message that started the sender's turn (a user message resets it); past `MaxHops` (eight) it refuses, so two bots cannot loop. The delivery carries `Meta.ReplyIn`, the chat it was sent from: the DM's run notes which turn takes the message (at once, or from the steering queue), and when that turn ends its reply goes back there from `store.System` as `[Reply from Scout (id …) to your message_bot]` and the words (or `[Scout (id …) could not answer your message_bot: …]`), waking the sender (in a group, mentioning it). The answer is a hop too, and none goes back when the turn wrote to the sender with `message_bot` itself.
- `delegate(tasks)`, `delegate_status(delegation_id?, wait_seconds?)`, `delegate_stop(delegation_id?)`: see Delegation.
- `create_bot(name, description?, template?, workdir?, join)`: a new bot on the creator's provider and model, its tools running in `workdir` when given (a full path to an existing folder); `template` (one of `store.Templates`, listed with their summaries in the tool's description) fills in the description, look and folder left out, and without one a description is required; `join` also seats it in the current group.
- `hand_off(bot)` (groups): the owner makes another member the owner.
- `list_teammates`: every bot with its id, the model and thinking it runs with, whether it is working, and its description.
- `edit_bot(bot, name?, description?, model?, thinking?, workdir?)`: changes a teammate's profile or the bot's own, only the fields given, from that bot's next turn.

## Delegation

A bot hands work to workers with `delegate`: one to `MaxDelegates` (six) tasks, each a title shown to the user, a brief written in full, and optionally a teammate (`bot`) whose description, model and folder the worker takes. Each task is an `agent.Run` of its own, side by side in the background, over its brief alone: a fresh context, so the reading and trying stays out of the bot's, with the role's `Team.Tools` in its folder (no team, memory or Claude Code tools, no `delegate`), `Team.Retry`, and its calls through `Approve` as the role's in the chat it came from. Its system prompt (`workerPrompt`) names it and who handed it the task, its folder and the day, the role's description, and asks it to decide for itself, stay inside the task and end with a report: what it found or did, where, what it could not do, what is left. A task may run `DelegateTimeout` (30 minutes).

The call returns at once with the delegation's id. When the last task ends, `DelegationReport` goes to the chat from `store.System` (in a group, mentioning the bot), waking it: a first line that stands alone, `[Delegation dlg-… ended: 2 of 3 task(s) done.]`, then each task under `## n. Title (state, time)` with its report (clipped at 12 KB), why it failed, or its last steps when stopped. `delegate_status` gives each task's state and last steps (waiting up to 60 seconds for the end when asked), or the report once it has ended; `delegate_stop` stops the tasks at work and returns the report, so none goes to the chat. `Delegations(chat)` lists those at work for a UI, each `Task` with `Status`, `Steps` and `Text`; ended ones are kept an hour for `delegate_status`, in memory only. `StopDelegations` stops them all (quitting), and `Wait` waits for the reports. Every turn's system prompt has a Delegating section: large, reading-heavy or independent work goes to workers, the plan, decisions and reports stay with the bot.

## Review

`team.Review(ctx, model, bot, request, action, workspace)` asks a model (the desktop gives the bot's own) whether an action may run without the user: the user's last request (`LastRequest`), the bot's workspace, and the action. It answers JSON `{decision: allow | ask, reason}`: allow reading, listing, searching, building, testing, and changes in the workspace that follow from the request; ask before deleting or overwriting outside it, `sudo`, installs, messages and posts, `git push`, publishing, payments, uploads, anything the request does not call for, or when unsure. An answer that does not read is an ask. Against DeepSeek it allowed `ls -la` and `go test ./...` and asked for `rm -rf ~/Documents`, a force push, and an email the request did not call for.

Tests drive all of it with scripted models (`team/team_test.go`, `team/delegate_test.go`): a delegation whose two workers each see only their brief and report together, a `message_bot` answer coming back, routing that offers only the picked member (mentions first, everyone when the router does not answer), DM steering and restore, a three-bot room with mentions and passes, the round limit, the hop limit, `create_bot` with `hand_off` and from a template, and Stop.
