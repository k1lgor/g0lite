# Architecture and status

g0lite is a pure-Go, cross-platform terminal coding agent: the ideas of Agent Zero Lite rebuilt as one native binary for Unix and native Windows. A scrollback TUI handles people; one-shot commands handle programs; a session IPC server lets commands and scripts reach a running session.

## Layout

| Path | What it is |
| --- | --- |
| `cmd/g0lite` | Entry point |
| `internal/app` | Boot, kernel, commands, kernel dispatch and glue |
| `internal/config` | Config roots, `config.json`/`.env` merge, trust, prompts, locking, atomic writes |
| `internal/hook` | Native `extensible` / `before` / `after` / `wrap` registry |
| `internal/command`, `internal/tool`, `internal/llm` | Commands, tools and model providers (chat completions, streaming, cache, replay) |
| `internal/agent`, `internal/compact`, `internal/steer`, `internal/wait` | Conversation loop, compaction, steering, waits |
| `internal/chat`, `internal/sessionipc` | Chat storage and cross-platform session control |
| `internal/inputbox`, `internal/markdown`, `internal/progress`, `internal/statusline` | Scrollback TUI |
| `internal/terminal` | Persistent shell tool: Unix PTY and native Windows ConPTY |
| `internal/plugin` | Plugin discovery, scanning, GitHub install/update/remove |
| `internal/skills`, `internal/contextfiles` | Skills and AGENTS.md context discovery |
| `internal/assets` | Embedded bundled `config.json`, prompts, skills and plugin metadata |
| `internal/bundled` | Bundled plugins (`acp`, `pipe`, `anthropic`, `bedrock`, `codex`, `gemini`, `goal`, `heal`, `image`, `subagent`, `tips`, `transcript`, `update`) |
| `internal/runtimeext` | Runtime extensions: manifests in config roots, child processes over JSON lines, dynamic commands and tools |
| `AGENTS.md`, `internal/AGENTS.md`, `internal/bundled/AGENTS.md` | Project contracts: DOX rules, architecture and package/hook contracts, bundled plugin contracts |

## Design contracts

- **Module:** `github.com/k1lgor/g0lite`, Go 1.26. Entry point `cmd/g0lite/main.go` → `internal/app.Main`.
- **Dependencies:** standard library plus `golang.org/x/sys`, `golang.org/x/text`, `golang.org/x/term` only. No Python, no WSL, no cgo at runtime.
- **Names:** binary `g0lite`; version `0.1.0` (`internal/version`); instance home `~/.g0lite` or `G0LITE_HOME` or `--home <folder>`; config roots `.g0lite`; env `G0LITE_*`; plugins `g0lite/<name>`.
- **One chat per process lifetime.** Changing chat restarts the process (`/clear`, `/new`, `/resume`, `/reload`, `/cwd`); state tied to a chat is not reused.
- **Scrollback only.** No full-screen interface, no mouse handling. Output, dialog and status rows are drawn around the input box in place.
- **Closest wins.** Config roots closer to the working directory override farther ones and the bundled installation root.
- **Everyone owns its concepts.** Lower layers stay free of upper-layer policy; bundled extensions never import bundled plugins.
- **Docs are the contract.** Behaviour changes land with their owning AGENTS.md and embedded docs updated.

The binding details live in **[AGENTS.md](AGENTS.md)**, **[internal/AGENTS.md](internal/AGENTS.md)** and **[internal/bundled/AGENTS.md](internal/bundled/AGENTS.md)**.

## Status

g0lite **v0.1.0**. All bundled extensions and the 13 bundled plugins are implemented and compiled in; config roots can still override prompts, skills, plugin metadata and load data plugins. Bundled `plugin.json` files use the `g0lite` compatibility field and `g0lite/<plugin>` names.

- **Platforms:** Linux and native Windows are verified end to end (native Linux/macOS/Windows builds, Unix PTY + Windows ConPTY terminal tool, Windows loopback-token / Unix socket session IPC). macOS builds against the same POSIX PTY code. Other Unix targets build; their terminal backend returns an unsupported-platform error until a PTY implementation is added.
- **Verification:** Go unit/package tests pass on Windows and Linux (Alpine); terminal integration tests pass on both (real ConPTY and real bash PTY); `go vet` is clean on both; interactive TUI, piped sessions, session forwarding, compaction/resume, `pipe`, `acp` and `subagent` were exercised end to end against a mock OpenAI-compatible server.
- **Data-first plugins:** Python `.py` extensions and plugins are never executed at boot; a plugin's `install.py` is not run on install. Config roots, prompts, skills, `plugin.json`, `tips.txt` and plugin data assets still load and override.
- **go-anything evidence:** `go/` holds the porting rules (`RULES.md`); the pre-rebrand parity recording and plan remain in the reference clone beside this module.

## Distribution

- Releases are built by `.github/workflows/release.yml` on `v*` tags: Windows/Linux/macOS × amd64/arm64 binaries (`CGO_ENABLED=0`, `-trimpath -ldflags="-s -w"`), `install.ps1`, `install.sh` and `SHA256SUMS`.
- `install.ps1` installs `g0lite.exe` + `g0.exe` into `%LOCALAPPDATA%\Programs\g0lite` and updates the user `PATH`; `install.sh` installs `g0lite` + `g0` into `~/.local/bin`; both verify SHA-256 and support `G0LITE_VERSION`, `G0LITE_INSTALL_DIR`, `G0LITE_REPO`.
- CI (`.github/workflows/ci.yml`) runs formatting, `go vet`, unit tests and terminal integration tests on Ubuntu and Windows.
- The repo module path is `github.com/k1lgor/g0lite`, so `go install github.com/k1lgor/g0lite/cmd/g0lite@latest` works without cloning.

## Notes

- `update` is safe for a standalone Go binary: it tracks the `update` mode, notice and command but has no installer/feed by default (`kind()` is empty).
- On-disk layout and environment variables are g0lite's own: `~/.g0lite`, `G0LITE_HOME`, `G0LITE_SESSION`, `G0LITE`, `.g0lite` roots and `g0lite/*` plugins.
- Config folders: a normal run creates and uses `~/.g0lite` (with the global config root `~/.g0lite/config/.g0lite`). Use `--home <folder>` or `G0LITE_HOME=<folder>` for another instance home. Per project, run `g0lite init` (or `/init`) in the folder to create and trust a `.g0lite` there; `g0lite init <folder>` does the same for another folder, and `g0lite init personal` keeps the folder's config in `~/.g0lite/config` instead of the project.
- Windows shells are assigned to kill-on-close Job Objects and subagent child processes get their own jobs, so no PowerShell or child agent outlives its parent. At most four terminal shells stay open per process; idle sessions above `0` close when a turn ends.
