# DOX framework

- DOX is the AGENTS.md hierarchy installed in this repository.
- Agents must follow DOX instructions across any edits.
- `AGENTS.md` files are binding work contracts for their subtrees.
- Work products, source materials, instructions, records, assets, and durable docs must stay understandable from the nearest applicable AGENTS.md plus every parent AGENTS.md above it.

## Read Before Editing

1. Read this root AGENTS.md.
2. Identify every file or folder you expect to touch.
3. Walk from the repository root to each target path.
4. Read every AGENTS.md found along each route.
5. If a parent AGENTS.md lists a child AGENTS.md whose scope contains the path, read that child and continue from there.
6. Use the nearest AGENTS.md as the local contract and parent docs for repo-wide rules.
7. If docs conflict, the closer doc controls local work details, but no child doc may weaken DOX.

Do not rely on memory. Re-read the applicable DOX chain in the current session before editing.

## Update After Editing

Every meaningful change requires a DOX pass before the task is done.

Update the closest owning AGENTS.md when a change affects:

- purpose, scope, ownership, or responsibilities
- durable structure, contracts, workflows, or operating rules
- required inputs, outputs, permissions, constraints, side effects, or artifacts
- user preferences about behavior, communication, process, organization, or quality
- AGENTS.md creation, deletion, move, rename, or index contents

Update parent docs when parent-level structure, ownership, workflow, or child index changes. Update child docs when parent changes alter local rules. Remove stale or contradictory text immediately. Small edits that do not change behavior or contracts may leave docs unchanged, but the DOX pass still must happen.

## Hierarchy

- Root AGENTS.md is the DOX rail: project-wide instructions, global preferences, durable workflow rules, and the top-level Child DOX Index.
- Child AGENTS.md files own domain-specific instructions and their own Child DOX Index.
- Each parent explains what its direct children cover and what stays owned by the parent.
- The closer a doc is to the work, the more specific and practical it must be.

## Child Doc Shape

Default section order: Purpose, Ownership, Local Contracts, Work Guidance, Verification, Child DOX Index.

## Project

**g0lite** is a pure-Go, cross-platform terminal coding agent: the ideas of Agent Zero Lite rebuilt as one native binary for Unix and native Windows. A scrollback TUI handles people; one-shot commands handle programs; a session IPC server lets commands and scripts reach a running session. It talks to models over chat completions or provider-native APIs and works through one tool, a persistent terminal (bash PTY on Unix, PowerShell ConPTY on Windows).

- **Module:** `github.com/k1lgor/g0lite`, Go 1.26. Entry point `cmd/g0lite/main.go` → `internal/app.Main`. Repository: https://github.com/k1lgor/g0lite.
- **Dependencies:** standard library plus `golang.org/x/sys`, `golang.org/x/text`, `golang.org/x/term` only. No Python, no WSL, no cgo at runtime.
- **Names:** binary `g0lite`; version `0.1.1` (`internal/version`); instance home `~/.g0lite` or `G0LITE_HOME` or `--home <folder>`; config roots `.g0lite`; env `G0LITE_*`; plugins `g0lite/<name>`.
- **Bundled assets:** prompts, `g0lite_docs` skill, bundled `config.json` and bundled plugin data are embedded from `internal/assets/files` and materialized into `$G0LITE_HOME/app` at boot.

## Zen

Binding for every change. Update this list as the project learns; never weaken it silently.

1. Minimal first. Every line, file and concept must earn its place. When in doubt, leave it out.
2. Zero bloat. Standard library first; only `golang.org/x/sys`, `x/text` and `x/term` beyond it. A new dependency needs the user's explicit approval.
3. The kernel only dispatches. `internal/kernel`, `internal/hook` and the registries in `internal/command`, `internal/tool`, `internal/llm` and `internal/statusline` decide the shape; behavior lives in extensions and bundled plugins.
4. Everything is extensible through hook targets. Crossroads are hook targets (`core.*`, `extensions.*`) so extensions and plugins can change them without touching the caller.
5. Features arrive as extensions or plugins. Adding a user-facing feature should not require rewriting the kernel; bundled plugins can be turned off with `/plugins`.
6. Load once. Registrations and config happen at boot; `/reload` replaces the process. No watchers for config or code.
7. Closest wins. Config roots closer to the working directory override farther ones and the bundled installation root.
8. Scrollback only. No full-screen interface, no mouse handling. Output, dialog and status rows are drawn around the input box in place.
9. One command set for people and computers. Every command works as `/name` in the session, as `g0lite name`, and forwarded to a running session with `--session=<id>` / `G0LITE_SESSION`.
10. Use what exists. Prefer what the standard library or existing package already does before writing new code.
11. Docs are the contract. A change is not done until the owning AGENTS.md says what is now true. Keep `prompts/`, tool descriptions and `SKILL.md` terse and accurate; never advertise what the binary does not do.
12. Structures leave room. Handed-around structures (`hook.Call`, `inputbox.Box`, `tool.Step`/`Result`, `statusline.Item`, `llm.Provider`, `plugin.Plugin`, `agent`/`chat` metadata) carry an `Extras`/metadata map for extension data.
13. One way to ask. Anything that needs the user's answer uses `internal/inputbox` (a `Box` with a `Label`, choices, secret or keys-only), never terminal reads or custom lists. Commands check `inputbox.Asking()` and otherwise report or take arguments.
14. A process keeps its own settings. Config is merged at start into memory; a command saves the change and applies it to its own process. Other processes see it after restart or `/reload`.
15. Everyone owns its concepts. Lower layers stay free of upper-layer policy: `hook` has no knowledge of `command`, `command` none of `agent`, bundled extensions never import bundled plugins; a plugin imports bundled extensions through their public packages.
16. Nothing unused. Delete dead code, settings and docs; keep only what extensions and users can reach.
17. One chat per process lifetime. Changing chat restarts the process (`/clear`, `/new`, `/resume`, `/reload`, `/cwd`); state tied to a chat is not reused for another.

## Architecture

| Path | What it is |
| --- | --- |
| `cmd/g0lite` | Entry point, calls `app.Main` |
| `internal/app` | Boot, `--home`, bundled registrations, trust prompt, built-in commands, model commands, plugin commands, session server, restart |
| `internal/config` | Config roots, personal roots, trust, `config.json`/`.env` merge, atomic writes, lock, prompts, `init`/`Paths` helpers |
| `internal/hook` | Native `before` / `after` / `wrap` hook registry keyed by target string |
| `internal/kernel` | Input dispatch and turn serialization, `core.kernel.*` hooks |
| `internal/command` | Command registry shared by slash, argv and forwarded sessions |
| `internal/agent` | Conversation, system prompt sections, model loop, tool calls, notes, compaction boundary |
| `internal/llm` | Providers, model APIs (`chat`, `anthropic`, `gemini`, `codex`), streaming, retries, usage, cache marking, replay |
| `internal/tool`, `internal/tooltext` | Tool registry, steps/results, fallback text tool calls |
| `internal/compact`, `internal/promptcache` | Context size/compaction, prompt-cache accounting |
| `internal/steer`, `internal/wait` | Steering messages, pause/stop/continue, `/wait` |
| `internal/chat`, `internal/sessioncore`, `internal/sessionipc`, `internal/sessionstate` | Chat storage/metadata, session command replies, Unix socket / Windows loopback IPC, session state |
| `internal/inputbox` | Raw key reader, boxes and dialogs, scrollback drawing, status/hints/notes, resize handling, serialized terminal output |
| `internal/markdown`, `internal/progress`, `internal/statusline`, `internal/ui` | Markdown layout, live tool/reply progress and `/verbosity`, status line items, text I/O and colors |
| `internal/skills`, `internal/contextfiles` | Skill discovery; `AGENTS.md` context discovery |
| `internal/plugin` | Plugin discovery, toggles, GitHub manifest/tarball install/update/remove, warnings/version checks |
| `internal/runtimeext` | Runtime extensions: discover `<root>/extensions/<name>/extension.json`, spawn child processes, JSON-lines protocol, register commands/tools dynamically |
| `internal/terminal` | Persistent shell tool: Linux/macOS PTY, Windows ConPTY + PowerShell, background sessions, `/terminals` |
| `internal/paste`, `internal/termtext`, `internal/jsonv` | Paste/clipboard markers, terminal cell measurement/cut, ordered JSON helpers |
| `internal/assets` | Embeds `internal/assets/files` and materializes it into the installation root |
| `internal/bundled` | Bundled plugins compiled in and gated by plugin toggles (see child DOX) |

### Config hierarchy

- A config root is a folder named `.g0lite` that may hold `prompts/`, `skills/`, `plugins/`, `config.json`, `.env` and `AGENTS.md`.
- Instance home: `G0LITE_HOME`, `--home <folder>` (leading launch flag), or `~/.g0lite`. The installation root `<home>/app` is materialized from embedded assets at every boot; files there are refreshed when their embedded content differs, so edits to `app/` do not persist.
- Global personal root: `<home>/config/.g0lite`; per-folder personal root: `<home>/config/<folder without volume anchor>/.g0lite`. `config.Personal(folder)` owns this mapping.
- Roots, closest first: for cwd and its ancestors, the personal root for that folder, then the folder's own `.g0lite` when trusted, then `.agents` for skills when trusted; then `~/.agents` for skills; then the installation root.
- `Projects` lists folders with `AGENTS.md`, a `.g0lite` dir (not the instance home) or `.agents/skills`; trust answers live in `<home>/trust.json`. Bundled extensions must never write into a project `.g0lite`; `config.Closest()` selects the writable root (personal root for the closest project or global).
- `init` (and `init shared`) creates and trusts `<cwd>/.g0lite` (with `extensions/` and `skills/`); `init <folder>` does the same for a folder; `init personal` creates the personal root instead; in the home folder itself `init` uses the global root and other forms are refused.
- Assets override at runtime: prompts are read from roots closest-first, then plugin prompt folders; skills are discovered from plugin skill folders first, then roots furthest-to-closest, so a closer config root wins; `disable-model-invocation: true` in a closer copy hides farther ones.

### Boot and lifetimes

- `app.Main`: parse `--home`, materialize assets into `<home>/app`, set config dirs, parse launch options (`chat.ParseLaunch`: `--session=`, `--isolated`, `--config=<json>`), load `.env` (`config.LoadEnv`), register bundled hooks/commands/providers/plugins, ask trust for unknown project folders (unless the command is `trust`), run `kernel.Run`.
- Restart (`restartWith`) shuts down, computes resume args (`chat.RestartArgs`: resumes a saved chat, keeps `--isolated`), then replaces the process: `syscall.Exec` on Unix; on Windows starts the new process and exits the old one at once so old readers do not steal input.
- `--isolated` opens and saves a fresh chat (or resumes one) and selects the chat folder as the config local layer; `/clear` and `/new` clone isolated settings into a fresh isolated chat.

### Bundled plugins and assets

- Thirteen bundled plugins are compiled in under `g0lite/<name>`: `acp`, `pipe`, `anthropic`, `bedrock`, `codex`, `gemini`, `goal`, `heal`, `image`, `subagent`, `tips`, `transcript`, `update`.
- The `subagent` plugin adds the `subagent` tool: up to `subagents.max` tasks run as parallel `g0lite --isolated pipe` child processes (env `G0LITE_SUBAGENT_CHILD=1` stops recursion), at most `subagents.max` at once. `subagents.max` defaults to 3 and accepts 1-16 (values above 16 clamp to 16). Each task may declare exclusive `write` scopes (files or folders ending in `/`); overlapping scopes are rejected before spawning, the child preamble repeats the rule, and a git post-check warns about files changed outside declared scopes. Results are combined into one tool result for the parent to synthesize.
- Their metadata and data assets live under `internal/assets/files/plugins/g0lite/<name>/` (`plugin.json`, `prompts/`, `skills/`, `tips.txt`). `plugin.Loaded` gates Go registration in `app.registerOptional` via `pluginEnabled`.
- Python `.py` extensions and `install.py` are never executed. Config roots and plugins still contribute prompts, skills, `plugin.json`, `tips.txt` and data assets.
- Runtime extensions (default on; `"runtime_extensions": false` disables) add commands and tools without rebuilding: `<config root>/extensions/<name>/extension.json` with a `command` argv runs a child process talking JSON lines (`initialize`, `command`, `tool`) with g0lite. A manifest may declare `commands`/`tools`, otherwise the `initialize` reply does; `/reload` rescans. Project `.g0lite/extensions` follows trust. They are out-of-process helpers, not in-process hooks; see `internal/runtimeext` and `EXTENSIONS.md`.

## Developing g0lite

- Build both names: `go build -trimpath -o g0lite ./cmd/g0lite` and `go build -trimpath -o g0 ./cmd/g0lite` (or copy `g0lite` to `g0`; `.exe` on Windows); cross-compile with `GOOS=windows GOARCH=amd64` / `GOOS=linux GOARCH=amd64`.
- Tests use temporary homes and must not touch the real `~/.g0lite`.
- To run a checkout build against its own state: `env -u G0LITE_SESSION G0LITE_HOME=$PWD/tmp/home go run ./cmd/g0lite <command>` (bash); in PowerShell remove `Env:G0LITE_SESSION` and set `$env:G0LITE_HOME`.
- Never run a checkout test change against the user's installed `~/.g0lite`.
- Commit only when the user asks. Preserve unrelated work and uncommitted changes.

## Verification

- `gofmt -l .` clean.
- `go vet ./...` clean.
- `go test ./... -count=1` passes on Windows; when OS integration changes, also run the affected packages on Linux (PTY/terminal/inputbox/session code).
- Manual terminal checks after changing `internal/inputbox`, `internal/progress`, `internal/statusline` or `internal/header`: start the binary in a real terminal, exercise typing, menus/dialogs, resize, `/verbosity` levels and Esc behavior. Automated tests cover layout logic but not terminal emulator behavior.
- When changing `internal/assets/files/prompts` or `skills`, rebuild the binary so new embedded copies materialize; update `g0lite_docs/SKILL.md` if commands, flags or layouts change.

## Child DOX Index

| Child | Scope |
| --- | --- |
| [internal/AGENTS.md](internal/AGENTS.md) | Every `internal/` package: hook target families, registries, agent/LLM loop, compaction, TUI, config, chat/session IPC, terminal tool, plugin/skill discovery |
| [internal/bundled/AGENTS.md](internal/bundled/AGENTS.md) | Bundled plugins compiled into the binary (`acp`, `pipe`, providers, `goal`, `heal`, `image`, `tips`, `transcript`, `update`) |
