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

Use Git or keep a backup: Tandem has no undo. An approval from the other AI is a
second opinion, not a guarantee.

## Build from source

Install Go, then run `./build.sh` (in Git Bash on Windows). Run the tests with
`go test ./...`.

| File | Contents |
|---|---|
| `engine.go` | The workflows and prompts |
| `agents.go` | Running each agent and reading its output |
| `details.go` | Reading each account's plan and models |
| `server.go` | The local link between the window and the engine |
| `ui/index.html` | The interface |
| `platform_windows.go` | Window, folder picker, terminal |

MIT licensed. Not affiliated with Anthropic or OpenAI.
