# Tandem

A Windows app that puts Claude and ChatGPT on the same project. One leads, the
other checks its work, and you watch the exchange in one window.

Tandem runs the official command-line agents on your PC: Claude Code for Claude
and Codex for ChatGPT. It uses the accounts you sign in to there. It has no
server of its own and never sees your passwords or keys.

## Use it

1. Open `Tandem.exe`. It is not code-signed, so Windows may show a SmartScreen warning.
2. Follow the steps on the first screen to install and sign in to both agents.
   These are Claude Code and Codex, which are separate from the Claude and
   ChatGPT desktop apps.
3. Choose a project folder, describe the task and press Enter.

You need an account for each service that includes its coding agent, or API
billing. Both count Tandem's work towards your normal usage limits.

## Modes

**Build:** the lead writes a plan, the other checks it, the lead does the work,
and the other reviews it. Fixes and reviews repeat until the reviewer approves or
the review limit is reached.

**Discuss:** they debate your question, then the lead writes a conclusion. No
files change.

A follow-up message continues the same conversation until you choose **New
conversation** or another folder.

## Talking to them

**They can ask you.** The run waits while a question is open. Pick a suggested
answer, type your own, or choose **You decide**. The taskbar button lights up if
Tandem is in the background.

**They can ask each other** in the middle of a step. An agent can stop for at most
three questions per step.

**You can join in.** Send a message while they work, and each of them gets it at
the start of its next step.

## Pictures

**Send pictures** with the picture button, by pasting, or by dropping them on the
window, up to six per message. Both agents see them.

**They can show you pictures** of their work: an image in the project, or a picture of
an HTML page. Tandem takes that one with Microsoft Edge, without internet access, so
anything the page loads from the web is missing.

## Models and effort

Each agent has a menu by the message box for its model and its effort, which is
how long it thinks. The choices and the plan name come from Claude Code and Codex,
so they show what your account can use. **Default** leaves the choice to the tool.

## What the agents can do

| | Reviewing or discussing | Building |
|---|---|---|
| Claude | Read files only | Edit files in the folder. Commands need **Let Claude run commands** in **Settings**, and then run unsandboxed |
| ChatGPT | Codex's read-only sandbox | Codex's workspace-write sandbox |

If you have not chosen a Windows sandbox in Codex's `config.toml`, Tandem asks for
`unelevated`, which needs no administrator rights but isolates less than
`elevated`. Your own Claude Code and Codex settings still apply.

An approval from the other AI is a second opinion, not a guarantee.

## Undo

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
- There is no undo for folders over 1 GB or 20,000 files. Tandem tells you when a
  build starts without it.

Copies of the changed files stay in `%LOCALAPPDATA%\Tandem\undo` for your last five
projects. For anything important, still use Git or keep a backup.

## Build from source

Install Go, then run `./build.sh` (in Git Bash on Windows). Run the tests with
`go test ./...`.

| File | Contents |
|---|---|
| `engine.go` | The workflows and prompts |
| `agents.go` | Running each agent and reading its output |
| `details.go` | Reading each account's plan and models |
| `pictures.go` | Pictures to and from the agents |
| `undo.go` | Undo and redo |
| `server.go` | The local link between the window and the engine |
| `ui/index.html` | The interface |
| `platform_windows.go` | Window, folder picker, terminal |

MIT licensed. Not affiliated with Anthropic or OpenAI.
