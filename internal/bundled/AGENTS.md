# Bundled plugins

## Purpose

The features g0lite ships as plugins: Go ports of the bundled g0lite plugins, compiled into the binary under the `g0lite/<name>` namespace. Each is registered only when its plugin is enabled, can be turned off with `/plugins`, and keeps its metadata and data assets under `internal/assets/files/plugins/g0lite/<name>/`.

## Ownership

| Package | Plugin name | Owns |
| --- | --- | --- |
| `acp` | `g0lite/acp` | `/acp` router and `acp worker` for the Agent Client Protocol over stdin/stdout JSON-RPC lines; session worker bridges over the session socket |
| `pipe` | `g0lite/pipe` | `/pipe --check` marker and `--isolated [resume <id>] pipe`: one steerable turn over JSON lines, protocol only on stdout |
| `providers` | `g0lite/anthropic`, `g0lite/bedrock`, `g0lite/codex`, `g0lite/gemini` | Provider presets and native APIs: Anthropic Messages, Bedrock (chat completions + `BEDROCK_API_KEY`), Codex ChatGPT subscription device login/responses, Google Gemini generateContent |
| `goal` | `g0lite/goal` | `/goal` command: persistent goal per chat, goal prompt rounds, status item, edit-in-box capture |
| `heal` | `g0lite/heal` | Retry recovery inside `llm.Complete` for empty replies (`extensions.llm.complete`) |
| `image` | `g0lite/image` | `/image <path>` attachment, image prompt section, refused-image removal/retry |
| `subagent` | `g0lite/subagent` | `subagent` tool: parallel child `g0lite --isolated pipe` agents (default max 3, configurable 1-16) with exclusive write scopes, combined result, prompt section `prompts/subagent.md` |
| `tips` | `g0lite/tips` | `/tips` list from config roots and loaded plugins, tip of the moment under a running answer |
| `transcript` | `g0lite/transcript` | `/transcript` full conversation view, timestamping, full-screen scrollback viewer |
| `update` | `g0lite/update` | `/update [check | -y | on | off]`, update notice on start/F8 dismiss; no installer or feed by default |

## Local Contracts

- **Registration is gated and compiled in.** `app.registerOptional` calls each package's `Register()` (or `providers.RegisterAnthropic()`, `RegisterBedrock()`, ...) only when `plugin.Loaded` contains `g0lite/<name>`. A disabled plugin must leave no command, hook, tool, provider preset or status item behind. `Register()` is idempotent (duplicate call is a no-op) and designed to survive `hook.Reset()` in tests where needed.
- **Metadata and data live in assets, not Go.** `plugin.json` (`name`, `title`, `description`, `version`, `"g0lite": ">=0.1"`, optional `dependencies`), `prompts/`, `skills/`, `tips.txt` belong under `internal/assets/files/plugins/g0lite/<name>/`. Prompt text is read through `config.Prompt(name)` (e.g. `goal`, `image`); never hardcode user-facing prompt bodies in Go when the bundled asset already holds them.
- **Hook targets owned here** (registered through `hook` and therefore visible to third-party extensions):
  - `acp`: `extensions.session.receive` before (`type: "acp"` messages), `extensions.agent.stream`, `extensions.tools.start`/`finish`, `extensions.chat.change` before, `extensions.progress.begin` before; command `/acp`. Worker processes are launched as `--isolated [resume <id>] acp worker` and talk over the worker's session socket (`{"type":"acp","message":...}`). A worker refuses `chat.change` and needs `--isolated`; terminal TTY is refused.
  - `pipe`: `extensions.agent.stream`/`say`, `extensions.tools.start` emit `delta`/`assistant`/`tool`; `extensions.progress.begin`, `extensions.input.echo`, `core.kernel.answered`, `core.ui.read` are suppressed while the sink is active; command `/pipe`. Requires `--isolated`, non-TTY stdin, not forwarded, one active pipe. Protocol: `{"session"}`, `{"code"}`, `{"output","code"}` for commands, `{"delta"}`, `{"assistant"}`, `{"tool"}`, `{"done":true}`, `{"error"}`.
  - `providers`: presets are installed in `llm.Presets` and API functions in `llm.APIs` only by the designated `Register*` call (`anthropic`, `bedrock`, `gemini`, `codex`); hooks: `extensions.llm.auth` (gemini key header), `extensions.llm.models` (model listing per API), `extensions.llm.fetch` (codex auth headers/session id), `extensions.model.choose_provider` (codex device login on interactive choose). Codex tokens live in `.env` (`CODEX_ACCESS_TOKEN`, `CODEX_REFRESH_TOKEN`), read from disk per request.
  - `goal`: `extensions.agent.turn` after (follow a finished turn), `extensions.statusline.items` (`goal` item at order 1), `extensions.input.draw` before (remember session box for `goal edit`), command `/goal [text | pause | resume | finish | fail | edit | clear | limit <rounds>]`, prompt asset `prompts/goal.md`. Goal state lives in chat meta under `goal` (`text`, `state` = `active`/`paused`/`finished`/`failed`); `goal.limit` config defaults to 50, no-progress threshold is 2 rounds; active goals start another turn after each completed turn unless paused/finished/failed or a wait/steering message blocks.
  - `heal`: `extensions.llm.complete` after hook inside `llm.Complete`; retries empty replies twice (second with an `EMPTY` nudge), then errors with `The model sent three empty replies in a row.`
  - `image`: command `/image <path>` accepts png/jpg/jpeg/gif/webp; `extensions.agent.sections` adds `image` prompt section (`prompts/image.md`); `extensions.llm.complete` wrapper removes images from newer then older messages on refusal (not unavailable/canceled) and prints how many were removed; a saved chat is rewritten via `agent.Restart`.
  - `subagent`: tool `subagent` (`{tasks: [{title, prompt, write?}]}`, up to `subagents.max` tasks: default 3, allowed 1-16, >16 clamps to 16); `extensions.agent.sections` adds the `subagent` prompt section (`prompts/subagent.md`, `{max}` replaced with the configured limit); `extensions.tools.title` shows `N tasks` after the tool name (`subagent  N tasks`); `extensions.progress.under` adds the task tree under the `subagent` step row (running and final): `◌` waiting/queued, pulsing `◐` running with the child's latest `tool` event as detail, `✔` done with the first answer line, `✖` failed with the error; state is keyed by the step from `tool.StepFrom(ctx)` and cleaned on `extensions.tools.finish` after progress prints it. Each task runs as a child `g0lite --isolated pipe` (env `G0LITE_SUBAGENT_CHILD=1` makes `Register` a no-op, so children cannot spawn subagents; on Windows the child process is attached to a kill-on-close Job Object and the job is terminated on cancel/exit so the child and its shells never outlive the parent) with `prompts/subagent-child.md` and its write scope as preamble; `write` paths are relative to cwd, folders ending in `/`, normalized (`\` to `/`), matched case-insensitively, and overlapping scopes reject the whole call before any child starts. The tool schema's `maxItems`, tool description `{max}` and concurrency slots all use the `subagents.max` value captured at `Register`. The tool waits for every child, runs a `git status` before/after check and warns about files changed outside declared scopes, then returns one combined result.
  - `tips`: command `/tips`; `extensions.progress.rows` adds the timed tip row (`Tips.RowsHook`); tips are read once from roots and loaded plugins (`tips.txt`), trimmed, collapsed and deduplicated.
  - `transcript`: command `/transcript`; text is built from `agent.Messages()` excluding system (`Thinking`, `User`, `Assistant`, `Tool call:`, `Tool result`) with timestamps stored in message `_extras["transcript.time"]` by `extensions.agent.keep`/`restart`; local TTY uses a keys-only viewer over the scrollback; otherwise prints text. `extensions.input.show`/`echo` are held while viewing; `extensions.progress.rows` suppressed.
  - `update`: command `/update [on | off | check | -y]`; `core.kernel.start` start notice (background, only when asking and mode is on); `extensions.input.notes` + F8 key dismiss; config key `update` = `on`/`off`. Standalone builds have `Kind() == ""` and `ReleaseURL == ""`: `update`, `update check`, `update -y` return `This g0lite binary is not managed by an installer: update it by building it from source`.
- **Plugin model stays data-first.** Python `.py` extension code and `install.py` are not executed in g0lite; bundled functionality must be Go code in these packages. `plugin.Problems` checks the `g0lite` version requirement against `internal/plugin.Version` (= `internal/version.Version`), not the old Python compatibility key.
- **Shared state is process-wide and chat-scoped carefully.** A bundled plugin's in-memory state (goal rounds, pipe sink, ACP workers, transcript viewing flag) belongs to the process; chat changes restart the process. ACP spawns a worker process per session instead.
- **Do not import `internal/bundled/...` from non-bundled extensions or from each other unless required.** Bundled `internal/app` registers them; shared helpers should move to `internal/<pkg>` or a provider package only where all users are bundled plugins.

## Work Guidance

- Keep plugin prompts and tips terse and platform-accurate (Windows terminal is PowerShell; bash on Unix; g0lite commands are `$G0LITE ...` / `& $env:G0LITE ...`).
- When adding a command, register it inside the package's `Register()` (or `init` only if it is core, never for gated plugins) and document options in the `command.Command.Options` so `/help` lists them.
- Protocol plugins (`acp`, `pipe`) must keep stdout protocol-only and send human/tool output to stderr; do not break line framing (one JSON object per line, size limits from `sessionipc`).
- Providers must preserve their API-specific message conversion (`_extras` such as reasoning replay/encrypted content) and usage mapping; tests in `providers` cover these adapters.
- Tests: each bundled package has unit tests next to its code (`internal/bundled/*/*_test.go`), plus end-to-end checks from `internal/app/integration_test.go` where relevant. Use temporary homes and `config.SetDirs`/`config.ResetState`; never touch the user's `~/.g0lite`.

## Verification

- `go test ./internal/bundled/... -count=1`.
- `go test ./... -count=1` after changing shared hook targets or provider APIs.
- Rebuild both names (`go build -trimpath -o g0lite ./cmd/g0lite` and `-o g0 ./cmd/g0lite`; `.exe` on Windows) and run `g0lite plugins list` plus a quick command smoke (`tips`, `transcript`, `goal`, `image`, `pipe --check`, `acp` initialize) in an isolated `G0LITE_HOME`.
- For `providers`, check that toggling the plugin off with `/plugins off g0lite/anthropic` (etc.) removes its preset after `/reload`.
