# Changelog

## 0.1.6

- Tasks: a bot can take on work that runs on its own, in the background, and report when it is done. Ask Chef for something bigger and it assigns it to the right teammate as a task; Chef coordinates and no longer does the work itself.
- Work in steps becomes a task tree: a stage with subtasks, the ones that wait for nothing running side by side and the rest after the work they need. A stage reports once, when all of it is ready.
- The sidebar has a Tasks page, with a list and a plan view (the steps in order, side by side ones together, the critical path marked) and a count of what needs you, and a Routines page with every bot's routines and their next runs.
- Done and cancelled tasks leave the board after a week of quiet (3 days, 30 days or never, under More); Archive and Unarchive are in a task's sheet.
- A group can work in a project folder: set it in the group's sheet, and its members run their commands there.
- The chat bar's Tasks is now Running.
- Long chats: a model with a large window is summarized at 200k tokens at most (Settings › Models › Context › At most), and chats are no longer summarized earlier than their setting says.

## 0.1.5

- The bots can run on another computer, a server that is always on: install baggyd there (one line: `curl -fsSL https://github.com/zucchiniEvader/baggy/releases/latest/download/baggyd-install.sh | sh`), then paste the link it prints in Settings › General › Runtime. Baggy then shows that server's bots, chats and settings, and approvals come to this window. Both computers must be on the same Tailscale network.
- The sidebar's foot names the server, or says when it cannot be reached; Baggy reconnects by itself.

## 0.1.4

- Replies render with MyGo's own Markdown view: code blocks with syntax colors and a Copy button, proper tables, quotes and task lists.
- A reply streams in smoothly, a word at a time, and half-written formatting already shows as it will end up.
- Built on MyGo 0.7.3.

## 0.1.3

- A bot's reply now shows on its own, its thinking, searches and tool calls folded under one line above it. While the bot works, the line says what it is doing now; once done, what it did. Click it to see every step.
- Group chats ask only the members a message calls for, rather than every member in turn: those you mention answer first, then the group's owner picks who else should speak. Quicker, and fewer "pass" turns.
- When a bot messages a teammate, the teammate's answer comes back to the chat it was asked from.
- Bots can delegate: hand up to six tasks to workers that run side by side, each with a fresh context, and get their reports back together. Good for research, going through many files, or comparing options. Running tasks shows each task and lets you stop it.

## 0.1.2

- Bots can hand coding tasks to your own Claude Code, signed in to your plan: turn on "Hand coding tasks to Claude Code" in a bot's sheet, under its folder. Claude Code works in the bot's folder in the background, its commands go through your Commands approvals, and the bot checks its report when it is done. The Engineer template has it on.
- Running tasks shows each Claude Code run: the task, its latest steps, what it said last, and Stop.

## 0.1.1

- New Bot starts from templates: Chef, Scout (research with sources), Writer, Coder, Secretary, Organizer and Critic, each with its own first messages to try. Two group templates set a team up at once: Writing Room and Research Team.
- Chef can create teammates from the same templates.
- Copy a reply as plain text or as Markdown.

## 0.1.0

The first release of Baggy: a desktop assistant whose bots chat with you one to one or together in groups.

- Bots with their own description, model, avatar, memory and working folder; Chef leads, and creates teammates when you agree.
- Group chats where members take turns, reply or pass, and hand work to each other.
- Providers on the Anthropic Messages API, OpenAI Chat Completions and Responses, with the server's model list to pick from.
- Tools for files, search and shell commands in real terminals, with approval or auto-review; MCP servers through codemode scripts, with their resources.
- Routines on a schedule, with checks that only start a turn when something is new.
- Attachments of any file, pictures fitted for the model.
- Updates from within the app.
