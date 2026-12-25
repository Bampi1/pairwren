# Pairwren

A Windows app that puts Claude and ChatGPT on the same project. They build
together or race each other, and you play with the result right next to the chat.

**[Download Pairwren for Windows](https://github.com/Bampi1/pairwren/releases/latest)** (free and open source)

![A snake game running in the preview, next to the conversation in which Claude built it and ChatGPT reviewed it](docs/build.png)

Pairwren runs the official command-line agents on your PC: Claude Code for Claude
and Codex for ChatGPT. It uses the accounts you sign in to there. It has no
server of its own and never sees your passwords or keys. It was called Tandem up
to version 0.2.1.

## Use it

1. Download the zip from the [latest release](https://github.com/Bampi1/pairwren/releases/latest),
   extract it and open `Pairwren.exe`. It is not code-signed, so Windows may show a
   SmartScreen warning.
2. Follow the steps on the first screen to install and sign in to both agents.
   These are Claude Code and Codex, which are separate from the Claude and
   ChatGPT desktop apps.
3. Choose a project folder, describe the task and press Enter.

You need an account for each service that includes its coding agent, or API
billing. Both count Pairwren's work towards your normal usage limits.

## Modes

**Build:** the lead does the work and the other reviews it. Fixes and reviews
repeat until the reviewer approves or the review limit is reached. With **Plan
before building** in **Settings**, they write and check a plan first.

**Race:** both build their own version at the same time, each in its own copy of
the project, so your folder stays as it is for now. You try them and pick one, and
only then see whose it is. You can also say what both should improve. Your pick goes
into your folder, and the winner leads from there. Both do the whole job, so a race
uses more of your limits than a build.

![Two versions of a countdown page side by side, with buttons to try and to pick each](docs/race.png)

**Discuss:** they debate your question, then the lead writes a conclusion. No
files change.

## Preview

Pages in the project run next to the chat, and follow the files as they change.

- **Point at it:** click something in the page and say what to change about it. The
  agents get the exact place.
- Errors on the page show up above it. **Ask them to fix it** writes the message for you.
- The page runs apart from the app and has no access to it. It can load well-known
  libraries and fonts, but nothing else from the internet, until you allow it.
- Projects that need a build step, such as React apps, show up once they are built.

**The agents see it, too.** After a build that has a page, Pairwren opens it in a
hidden browser: Edge, Chrome, or the one that Pairwren's own window runs in. If the
browser reports errors, the lead gets them and can fix them once. The reviewer gets a
picture of the page, what the browser said and what changed.

## Conversations

Conversations are kept on your PC, up to the last 100. Open one in the sidebar to
read it or to go on where you stopped. To start fresh, choose **New conversation**.

## Usage

The sidebar shows how much of each 5-hour limit is used, if the tool reports it.
Each run ends with what it used, which includes anything else you did with that
account in the meantime.

- If one of them reaches its limit in the middle of a build, the other can take over.
- A run that has used 20% of a 5-hour limit pauses and asks you before its next step.
  You can change the number in **Settings**. It cannot pause in the middle of a step.
- Your connectors, plugins and skills are off, because their descriptions are sent
  again with every request. Turn on **Use my connectors and plugins** for a job that
  needs them. MCP servers in Codex's own `config.toml` are always loaded.
- The lead uses the most, so swap who leads to spare the other account. A smaller
  model, lower effort and a new conversation for a new job also save a lot.

## Talking to them

**They can ask you.** The run waits while a question is open. Pick a suggested
answer, type your own, or choose **You decide**. If Pairwren is in the background,
its taskbar button lights up and you hear a short chirp, which you can turn off in
**Settings**.

**They can ask each other** in the middle of a step. An agent can stop for at most
three questions per step.

**You can join in.** Send a message while they work. The one that is working gets it
right away, and the other at the start of its next step.

## Files and pictures

**Send files** with the paper clip, by pasting, or by dropping them on the window, up
to ten per message and 50 MB each. Pairwren copies them to `attachments` in the project
folder, so both agents can open them and the project can use them. Word, Excel and
PowerPoint files also get a `.txt` with their text. What an agent can make of other
kinds, such as music or video, depends on the agent.

**Send pictures** the same way, up to six per message. Both agents see them, and they
are not copied to the project.

**They can show you pictures** of their work: an image in the project, or a picture of
an HTML page.

## Models and effort

Each agent has a menu by the message box for its model and its effort, which is
how long it thinks. The choices and the plan name come from Claude Code and Codex,
so they show what your account can use. **Default** leaves the choice to the tool.

## What the agents can do

| | Reviewing or discussing | Building |
|---|---|---|
| Claude | Read files only | Edit files in the folder. Commands need **Let Claude run commands** in **Settings**, and then run unsandboxed |
| ChatGPT | Codex's read-only sandbox | Codex's workspace-write sandbox |

If you have not chosen a Windows sandbox in Codex's `config.toml`, Pairwren asks for
`unelevated`, which needs no administrator rights but isolates less than
`elevated`. Your own Claude Code and Codex settings still apply.

An approval from the other AI is a second opinion, not a guarantee.

## Changes and undo

**See changes** after a build shows each file line by line.

**Undo last build** puts back the files that the last build changed. You see the
list first, and you can reverse it with **Redo**.

- It changes a file only if its content is still exactly what the build left. Files
  you edited since stay as they are, and so do links and files it cannot read.
- If one file cannot be written, it reverses the others and changes nothing.
- It covers the project folder only, without `.git`, `node_modules`, Python virtual
  environments and `__pycache__`. It does not undo Git commits, or what a command
  did elsewhere on your PC.
- An edit you make to a file while an agent is working on it counts as part of the
  build.
- There is no undo for folders over 1 GB or 20,000 files. Pairwren tells you when a
  build starts without it.

Copies of the changed files are kept for your last five projects. For anything
important, still use Git or keep a backup.

## Where things are kept

What Pairwren keeps is on your PC, in `%LOCALAPPDATA%\Pairwren`:

| Folder | Contents |
|---|---|
| `chats` | Your conversations, with their pictures |
| `undo` | What undo needs |
| `race` | The copies for a race, which are deleted when it ends |

Your settings are in `%APPDATA%\Pairwren\settings.json`. Claude Code and Codex keep
their own records of what they did, in `.claude` and `.codex` in your user folder.

## Build from source

Install Go, then run `./build.sh` (in Git Bash on Windows). Run the tests with
`go test ./...`.

| File | Contents |
|---|---|
| `engine.go` | The state of a conversation, and what the user can do |
| `flow.go`, `steps.go`, `race.go` | Building and discussing, a single step of it, and races |
| `agents.go`, `claude.go`, `codex.go` | Running each agent and reading its output |
| `details.go`, `limits.go` | Each account's plan, models and usage |
| `preview.go`, `look.go`, `camera_windows.go`, `ui/helper.js` | The preview, and checking pages in a browser |
| `chats.go` | Saved conversations |
| `diff.go`, `undo.go` | What a build changed, undo and redo |
| `files.go`, `pictures.go` | Files and pictures to and from the agents |
| `server.go`, `ui/` | The interface, and its local link to the engine |
| `platform_windows.go` | Window, folder picker, terminal |
| `oldname.go` | Taking settings and undo along from the old name |

MIT licensed. Not affiliated with Anthropic or OpenAI.
