# Internal packages

## Purpose

The Go packages behind `cmd/g0lite`, grouped by ownership, with the contracts that change code must keep. The root `AGENTS.md` holds project rules, build/test workflow and the config hierarchy; this file covers package boundaries and the hook/registry interfaces between them. The bundled plugins have their own child doc.

## Ownership

| Package | Owns |
| --- | --- |
| `app` | `Main`, `--home`, boot wiring and hook registration, trust prompt, built-in commands (`/help`, `/init`, `/cleanup`, `/reload`, `/exit`, `/trust`, `/info`, `/cwd`, `/title`, `/redraw`, `/clear`, `/resume`, `/sessions`, `/config` helpers), provider/model/params/reasoning commands, `/plugins` commands and manager token, session IPC server wiring, restart |
| `config` | Instance home and installation root, personal roots, `Roots`/`Projects`/trust, `config.json` and `.env` load/save/merge, `Prompt`, atomic `Write` and `WithLock`, secrets helpers |
| `hook` | Hook registry: `Before`, `After`, `Wrap`, `Do`/`DoCtx`; `Call` with `Args`, `Result`, `HasResult`, `Err`, `Extras`, `Context`, `Original` |
| `kernel` | `Handle`/`Attempt`/`Message`, serialized `Answer`/`AnswerWait`, `Start`, `Session`, `Run`; fires `core.kernel.message`, `core.kernel.answer`, `core.kernel.start`, `core.kernel.answered` |
| `command` | Command registry; `Run` splits name/args, strips leading `/`/`-`, resolves aliases; hook targets `core.commands.run`, `core.commands.list_commands` |
| `agent` | Conversation state and persistence hooks, system prompt sections, `Turn`, `Respond`, tool-call loop, `Keep`/`Restart`/`GoOn`, attachments, notes, compaction integration |
| `llm` | Provider resolution and presets, API implementations (`chat`, `anthropic`, `gemini`, `codex`), streaming, retry/pace, usage, header/auth resolution, cache breakpoint marking, replay, model listing |
| `tool` | Tool registry, `Step`/`Result` lifecycle, `run`, `invoke`, title/shorten/group, `extensions.tools.*` targets |
| `tooltext` | Text-only tool-call fallback (`tooltext.prompt/read/write` hooks) |
| `compact` | Token size estimate, `/compact`, `/context`, limits, compaction request/summary/restart and auto-compaction hooks |
| `promptcache` | Prompt-cache accounting shown in reports and status item |
| `steer` | Steering messages (`waiting`/`queued`), pause/stop/continue, `/message`, Esc stop/pause dialog, `extensions.steer.*` |
| `wait` | `/wait` timer and pause-release behavior |
| `chat` | Chat identity, meta, history, scrollback, saved chats, cleanup, tasks, restart arguments, launch options, folder layer for isolated chats |
| `sessioncore`, `sessionipc`, `sessionstate` | Incoming session message handling (commands captured), Unix socket / Windows loopback-token transport, capture/server state |
| `inputbox` | Raw terminal input, key table (`KEYS`), boxes and dialogs (`Box`, `Run`), completions/listing, layout/draw/cut, scrollback screen, status/hints/above/notes, resize settle, serialized terminal writes |
| `progress` | Turn rendering: live rows, streamed replies, tool rows, the four `/verbosity` modes, tips hook, `core.ui.write` tail tracking |
| `statusline` | Status items registry, packing/arrangement, `/statusline` dialog/command, `extensions.input.*` integration |
| `markdown`, `termtext`, `ui`, `header` | Markdown rendering, ANSI-aware cell measurement/cut, text I/O/color roles, session header and config hierarchy display |
| `contextfiles`, `skills` | `AGENTS.md` discovery and text; `SKILL.md` discovery, frontmatter and listing |
| `plugin` | Plugin discovery (`author/repo`), toggles, bundled/loaded plugins, metadata/version checks, GitHub manifest/tarball install/update/remove, `.install.json` |
| `runtimeext` | Runtime extension discovery and worker processes: `<root>/extensions/<name>/extension.json`, JSON-lines protocol, lazy/eager initialize, `command`/`tool` dispatch, `StopAll` on `extensions.commands.shutdown` |
| `terminal` | Persistent shell tool: Unix PTY (bash), Windows ConPTY (PowerShell), timeouts/follow, background sessions, `/terminals`, `extensions.terminal.spawn` |
| `paste` | Paste and clipboard markers, image parts, `extensions.agent.content` / clipboard image hooks |
| `assets` | `go:embed` of `internal/assets/files`; `Materialize` writes/refreshes `<home>/app` |
| `version` | `Version = "0.1.1"` |
| `jsonv` | Ordered JSON helpers used by config/history/meta |
| `bundled/*` | Compiled-in plugins; see [bundled/AGENTS.md](bundled/AGENTS.md) |

## Local Contracts

### Hooks and registries

- New behavioral crossroad = a hook target (`hook.Before/After/Wrap` around `hook.Do`/`DoCtx`). Keep the target name stable; callers supply the default behavior as the callback, a `Before` hook sets `Result`/`Err` to override or stop it, `After` hooks observe/change the result.
- Targets are grouped: `core.kernel.*`, `core.commands.*`, `core.ui.*`, `extensions.agent.*`, `extensions.chat.*`, `extensions.input.*`, `extensions.tools.*`, `extensions.llm.*`, `extensions.compact.*`, `extensions.steer.*`, `extensions.statusline.items`, `extensions.progress.*`, `extensions.session.receive`, `extensions.plugins.folders`, `extensions.terminal.spawn`, `plugins.g0lite.*` where noted in plugin packages. Check package doc comments before adding a target; reuse the existing family when possible.
- Registries (`command`, `tool`, `llm.Providers`/presets/`APIs`, `statusline` items, `hook`) are populated once during boot (`app.register*`). Tests that call `hook.Reset()` must re-register what they exercise; `resetForTest` helpers exist in several packages for that.
- `tool.Step` fields (`Tool`, `Text`, `OK`, `Began`, `Took`, `Output`, `Extras`) are what progress and transcript read; keep providers/tools filling them rather than special-casing tools in the UI. Tool results are cut at `tool.LIMIT`; interrupted calls end with `tool.INTERRUPTED`.

### Config, roots and trust

- `config.SetDirs(home, root)` is called once in `app.Main` after materializing assets. `config.Roots(cwd, false)` is closest-first and ends with the installation root; `config.Roots(cwd, true)` adds `.agents` roots for skills. Do not bypass `Roots`/`Closest` when reading or writing settings.
- `config.Write` is atomic (temp file + `replaceFile`; Windows falls back to rename-aside when rename-over-existing is denied). Use `config.WithLock` for config/trust writes.
- Trust entries are keyed by cleaned absolute project folder in `<home>/trust.json`. `config.Projects` only reports folders that actually bring `AGENTS.md`, `.g0lite` or `.agents/skills`.
- Bundle prompts/skills/plugin data live in `internal/assets/files`; every runtime install copies them to `<home>/app`. Do not edit `<home>/app` from code except through `assets.Materialize`; runtime overrides belong in config roots.

### Session and chat lifecycle

- `kernel.Answer` runs one turn at a time and calls `extensions.chat.restart`/`chat.RestartArgs` on restart. `kernel.AnswerWait` waits for completion. `core.kernel.answered` fires after the turn flag clears and prompts a UI refresh.
- `chat.Open` runs at `core.kernel.start`: isolated launches create/open a saved chat, `resume <id>` loads one, an interactive TTY opens a new one; piped/one-shot runs stay in memory. Only a saved chat has a folder under `<home>/chats/<id>/` (`meta.json`, `scrollback.jsonl`, `inputs.json`, optional `messages.jsonl`, isolated `config.json`/`.env`).
- Restart path: `app.restartWith` → `shutdown(true)` (cancels chat tasks, runs `extensions.commands.shutdown`) → `chat.RestartArgs` → `replaceProcess`. Unix uses `execve`; Windows starts the child and exits immediately so only one process reads stdin.
- Session IPC: Unix domain socket under a per-user private temp dir; Windows loopback TCP with a per-user random token and protected DACL. `--session=<id>` or `G0LITE_SESSION` forwards any command to the running session, whose output is captured through `sessionstate.Begin/End` and `core.ui.write` capture. The session exports `G0LITE_SESSION` and `G0LITE` (launcher path) to its shells.

### Input box, progress and UI

- `inputbox.OnTerminal()`/`Asking()` gate every dialog; `SetAsking(false)` is used while handling a forwarded command so commands cannot block on dialogs. `inputbox.Run` opens a `Box` on top of others and returns `(text, ok, err)`; cancel leaves `ok=false`. Session box stays open across prompts; `resetSessionBoxLocked` clears state without closing raw mode.
- All terminal writes and redraws are serialized through `outMu` (`Draw`/`Show`/`Echo`/`openBox`/`closeBox`/`Close`). Never call `Draw`/`Show`/`Echo` while already holding `outMu`; use the `*Hook` helpers (`drawHook`, `showHook`, `echoHook`, `traceHook`) inside locked sections.
- Box drawing uses `box.Drawn` row widths and cursor-up moves. Do not emit `CSI J`/clear-display in redraw paths; clear leftovers with `clearBelow` (save cursor, cursor-down + `CSI K`, restore), because ConPTY/mintty turns clear-down at the bottom into scrolls that wipe earlier prompts. `TestDrawShrinkClearsWithoutClearDisplay` guards this.
- `scanTokens` must treat consecutive `\x1b` bytes as separate Escape keys (long and fast `Esc Esc` behave the same: two `escape` presses). `leaveHandler` only closes dialog boxes (`Label != ""`) and never clears the session draft; `steer.interruptHandler` opens at most one stop/pause dialog while busy.
- Progress `/verbosity` modes: `minimal` (no tool rows), `compact` (`tools  ✔ ✔ · 4.2s`), `default` (one row per call with tool name, text, duration), `preview` (row + output rail, up to 5 lines, footer with more-count and exit status). Marks: pulsing `◐` running (Gopher Blue), `✔` success, `✖` failure, `◌` ongoing/background (amber). Colors come from `ui.COLORS` (`go`/`highlight` = Gopher Blue `#00ADD8`, `goLight` = Light Blue `#5DC9E2`, `success`, `error`, `warning`).
- `extensions.progress.under` (args `[step, width]`, After hooks append to `[]string`) adds rows under a step: progress calls it for every running step on each tick and again in `finishStep` to print the final rows. Rows from it replace the generic preview rail in `preview`; `progress.RunningMark()` gives plugins the pulsing running icon.
- Use `ui.Write`/`ui.Fail`/`ui.Paint`; no raw `fmt.Print` in runtime paths. Extensions that write output must respect `core.ui.write` hooks (screen capture/transcript suppression).

### Agent, tools and model contracts

- `agent.Turn` asks the model via `llm.Complete` with `tool.Schemas()`, runs all returned tool calls concurrently, keeps results as `tool` messages in call order, then calls `extensions.agent.more` and loops until no tool calls and no joined messages. `agent.Ready` waits for a running turn/compaction; `agent.Idle` rejects changes during work. `tool.Run` puts the running `*tool.Step` in the tool's context (`tool.StepFrom(ctx)`), so tools can attach live rows through `extensions.progress.under`.
- `llm.Providers()` merges configured `providers` over presets from config and enabled bundled provider plugins. `llm.Current()` errors when no provider/model is set. A provider's `api` selects an entry in `llm.APIs` (default `chat`); request `body`, `headers`, `ask`, `reasoning`, `cache_breakpoints` are honored there. Retries/waits use `llm.pace`; usage updates `llm.Usage`.
- Provider plugins (`anthropic`, `bedrock`, `codex`, `gemini`) register presets and APIs only when enabled; the `codex` device login is interactive by design and requires the `/provider` dialog.
- Compaction: `compact.Size` uses provider usage plus estimate (`len/4`); `/compact` requests the conversation with `prompts/compaction.md` and restarts with `compaction-summary.md`; `extensions.compact.*` hooks allow custom limits/reports/summaries. Auto-compaction runs before a message (`compact.fit`) and after tool steps (`grown`) with `compaction-continue.md` when tool calls were involved.
- Attachments (`agent.Attach`) go behind the next user message or into a user message after a step; images are `image_url` data URLs via `paste.Picture`.

### Terminal tool

- `internal/terminal` is the default model tool and is persistent per session number (default 0); the bundled `subagent` plugin adds the `subagent` tool (parallel `g0lite --isolated pipe` child processes, limited by `subagents.max`: default 3, max 16). Unix spawns `bash --noprofile --norc --noediting` in a PTY; Windows spawns `powershell.exe` with a dispatcher script in a ConPTY. `extensions.terminal.spawn` allows extensions to replace the spawn; the protocol expects the marker prompt printed by the custom command.
- At most 4 shells stay open per g0lite process (`maxShells`). Session 0 is the default and is kept; sessions above 0 are meant for parallel calls: creating a shell at the cap evicts the oldest idle extra session, and if only running/background sessions remain the call fails instead of spawning another. `extensions.agent.turn` After closes idle sessions above 0 at the end of every turn, so parallel-only shells do not accumulate; `prompts/terminal.md` tells the model to keep session 0 for sequential calls and to use wait/`input`/`reset` when a session is busy.
- Windows cleanup: each ConPTY shell process and each subagent child process is assigned to a Job Object with `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` (best effort; falls back when nested jobs are unavailable). `platformShell.close` calls `TerminateJobObject` so descendants such as detached `Start-Process` helpers die with the shell, and killing or closing g0lite kills its shells and subagent children instead of leaving PowerShell behind.
- `follow` timeouts: run `{30s no output, 30s no new output, 240s total, 2s quiet dialog}`, wait `{120,60,600,2}`; notes explain recovery and reuse of the same session. Background commands get a 1s grace and notify the agent on completion (`extensions.agent.more` / background watcher). `CloseAll` runs on `extensions.chat.end`.
- Windows: Ctrl+C via `\u0003` depends on the console; build/run tests in `shell_integration_test.go` are the authoritative smoke checks for spawn, state retention, background, kill.

### Plugins, skills, context

- `plugin.Found()` reads `<root>/plugins/<author>/<repo>/plugin.json` from all roots, closest copy winning; `plugin.Enabled()` applies `plugins` toggles from merged config over `plugin.json` `disabled`. `plugin.Loaded` is fixed at boot; toggling `/plugins on|off` takes effect at `/reload`.
- Plugins may contribute `prompts/`, `skills/`, `tips.txt` and data files. `plugin.Manager` installs from GitHub (`author/repo[@ref]`, `github:`); it never runs `install.py` and warns when present. Python extensions are ignored by design.
- `skills.Discover` reads config roots and loaded plugins, closest wins by folder name, filters `disable-model-invocation: true`. `contextfiles.Files` reads `AGENTS.md` from personal root, `.g0lite`, project root (when trusted), and global root in that order; `prompts/context.md` wraps them for the system prompt.
- `runtimeext.Load()` runs at the end of `app.boot()` (after tools from `registerOptional` exist). It scans `extensions/` under `config.Roots` furthest-to-closest (closest name wins) and then `plugin.Loaded` folders (roots win); it skips manifests with `enabled: false`, config `runtime_extensions: false`, or `extensions.<name>: false`. Manifest `commands`/`tools` register our wrappers immediately and the worker starts lazily on first call; without them the extension is initialized eagerly and registers what the `initialize` reply declares. Existing built-in command/tool names are never overwritten.
- Extension protocol (`internal/runtimeext`): one JSON object per line on stdin/stdout, every reply echoes the request `id` (`{"type":"initialize","protocol":1,...}` → commands/tools; `{"type":"command","name","args"}` → `output`/`code`/`error`; `{"type":"tool","name","args"}` → `text`/`ok`/`error`). The worker runs with `Dir` = extension folder; relative `argv[0]` with a separator resolves there; stdin EOF/kill stops it; request timeout/cancel kills and drops the worker; stderr tail is included in errors. `extensions.commands.shutdown` runs `StopAll` before process replacement/exit.
- Bundled `g0lite_docs/SKILL.md` and `prompts/*.md` are part of the product contract; when changing commands, flags, paths or platform behavior, update both the code and those embedded docs. The SKILL documents the runtime extension protocol too; keep it in sync with `internal/runtimeext`.

## Work Guidance

- Prefer adding a hook target or an extension file over special cases in `app`, `kernel` or `agent`.
- Keep packages small and single-purpose; helpers shared by several bundled plugins belong in a bundled package or `internal/<pkg>`, not in `internal/app`.
- Terminal/TUI behavior is hard to test automatically: after inputbox/progress/header/status changes, start the binary in a real terminal (Windows Terminal/cmd/Git Bash on Windows; bash on Linux/macOS), try typing, `Esc Esc`, dialogs, resize and each `/verbosity` mode.
- Do not reorder the hook layers: bundled extension behavior is registered in `app.boot`/`registerOptional`; plugin-specific behavior stays under `internal/bundled/<name>` and is registered only when enabled.

## Verification

- `gofmt -l .`; `go vet ./...`; `go test ./... -count=1`.
- On Windows also run terminal/PTY integration tests (`internal/terminal` shell tests use real ConPTY/PowerShell).
- On Linux (e.g. WSL) run the packages touched by OS-specific files; `internal/terminal`, `internal/inputbox`, `internal/sessionipc` compile and behave differently there.
- After asset/prompt changes rebuild the binary; `internal/assets` has no unit tests, so run `g0lite info` in a fresh `G0LITE_HOME` to confirm materialization.

## Child DOX Index

| Child | Scope |
| --- | --- |
| [bundled/AGENTS.md](bundled/AGENTS.md) | Bundled plugins compiled into the binary and their registration contracts |
