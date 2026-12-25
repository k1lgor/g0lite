<p align="center">
  <img src="assets/logo.png" alt="g0lite logo — a Go gopher peeking out of a terminal window" width="200" />
</p>

<h1 align="center">g0lite</h1>

<p align="center"><strong>A tiny, native terminal coding agent — pure Go, one binary, zero Python.</strong></p>

<p align="center">
  <a href="https://github.com/k1lgor/g0lite/actions/workflows/ci.yml"><img src="https://github.com/k1lgor/g0lite/actions/workflows/ci.yml/badge.svg" alt="CI" /></a>
  <a href="https://github.com/k1lgor/g0lite/releases/latest"><img src="https://img.shields.io/github/v/release/k1lgor/g0lite" alt="Latest release" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/k1lgor/g0lite" alt="MIT License" /></a>
</p>

<p align="center">
  <img src="assets/hero.png" alt="g0lite — a Go gopher coding at a glowing terminal with tiny subagent helpers" width="100%" />
</p>

g0lite turns your terminal into a focused AI coding partner. One persistent shell, streamed replies, goal loops, parallel subagents, plugins and hot-drop runtime extensions — all in a single native binary for Windows, Linux and macOS.

No WSL. No virtualenv. No cgo. No 400 MB Electron app. Just one fast executable that starts in a terminal and gets to work.

## Why g0lite?

- **One binary, two names, zero runtime dependencies.** Build `g0lite` and its short alias `g0` from the same pure-Go source with only `golang.org/x/sys`, `golang.org/x/text` and `golang.org/x/term`. No Python, no WSL, no cgo, no runtime to install.
- **Native where you work.** First-class native Windows (ConPTY + PowerShell) and Linux (PTY + bash). macOS builds on the same POSIX backend. No compatibility layer, no translation shim.
- **One tool, the terminal.** A persistent shell session plus up to three extra shells for parallel work, streamed model replies, steering, compaction, prompt caching, background terminals and waits.
- **Goes the distance.** Persistent `/goal` loops, session IPC, resumable chats, `--isolated` one-shot runs and structured `pipe`/`acp` modes for editors and scripts.
- **Subagents, built in.** Delegate independent tasks to parallel child agents with exclusive write scopes and a combined result — default cap 3, configurable up to 16 via `subagents.max`, recursive delegation impossible.
- **13 bundled plugins, extensible by design.** `acp`, `pipe`, `anthropic`, `bedrock`, `codex`, `gemini`, `goal`, `heal`, `image`, `subagent`, `tips`, `transcript`, `update`.
- **Drop-in runtime extensions.** Add a folder with an `extension.json` and a child process; new commands and tools appear after `/reload` — no rebuild required.
- **Clean, ownable layout.** `~/.g0lite`, `G0LITE_HOME`, `G0LITE_*`, `.g0lite` config roots, `prompts/`, `skills/`, plugins as `g0lite/<name>`.
- **Built for people and computers.** Every command works as `/name` in the session, as `g0lite <name>` from the shell, and forwarded to a running session with `--session=<id>`.

## Tiny by the numbers

Measured with the **actual v0.1.1 release binaries** and a real model on Windows 10 22H2 and WSL2 Linux (details in **[BENCHMARKS.md](BENCHMARKS.md)**):

- **8.3 MB** Windows / **7.9 MB** Linux release binary
- **10.3 MB** Windows / **8.3 MB** Linux resident memory idle
- **19.8 MB** Windows / **14.6 MB** Linux peak for a real one-word prompt
- **3 parallel subagents** (each with a shell): **~65 MB** total on Linux; **~298 MB** on Windows where PowerShell instances dominate

## Inspired by a0lite, powered by go-anything

g0lite is a pure-Go reimagining of **[Agent Zero Lite (a0lite)](https://github.com/agent0ai/a0lite)** by **agent0ai**. a0lite is a brilliant minimal coding agent, but it runs on Python and does not run natively on Windows (it needs WSL/uv), so we rebuilt the idea from the ground up as a true native Windows/Unix binary.

The port was carried out with **[boracomet/go-anything](https://github.com/boracomet/go-anything)**, which ports projects to Go one verified piece at a time.

**Huge kudos to both projects — g0lite stands on their shoulders.** ❤️

## Install

One command, no repo clone, no Python, no admin rights.

**Windows (PowerShell):**

```powershell
irm https://github.com/k1lgor/g0lite/releases/latest/download/install.ps1 | iex
```

**Linux / macOS:**

```sh
curl -fsSL https://github.com/k1lgor/g0lite/releases/latest/download/install.sh | sh
```

**Go developers:**

```sh
go install github.com/k1lgor/g0lite/cmd/g0lite@latest
```

The installers pick the right native binary for your OS/CPU, verify its SHA-256 checksum, install both **`g0lite`** and its short alias **`g0`**, and handle `PATH`. Prefer manual downloads? Grab an asset from [Releases](https://github.com/k1lgor/g0lite/releases/latest).

## Quick start

```sh
g0lite
```

That's it. On first run g0lite creates `~/.g0lite`, materializes its bundled app assets and opens the session directly in your terminal.

Want to build from source or cross-compile? See **[INSTALL.md](INSTALL.md)** — the `go build` path is documented there for development.

## Documentation

| Document | What's inside |
| --- | --- |
| **[INSTALL.md](INSTALL.md)** | One-line installers, manual downloads, `go install`, first run and build from source |
| **[USAGE.md](USAGE.md)** | Commands, flags, config roots, trust, sessions and plugins |
| **[EXTENSIONS.md](EXTENSIONS.md)** | Runtime extension protocol, plugins and native Go extensibility |
| **[ARCHITECTURE.md](ARCHITECTURE.md)** | Package layout, design contracts, platform support and verification status |
| **[BENCHMARKS.md](BENCHMARKS.md)** | Binary size and process memory measurements |
| **[AGENTS.md](AGENTS.md)** | Binding project contracts for contributors and agents |

## Status

**g0lite v0.1.1** — all bundled extensions and 13 bundled plugins are implemented and compiled in. Linux and native Windows are verified end to end with real PTY/ConPTY shells; macOS builds on the same POSIX PTY code. Full verification details live in [ARCHITECTURE.md](ARCHITECTURE.md).

## License

MIT — see [LICENSE](LICENSE).

---

Made with Go, caffeine and respect for tiny tools. **Gopher Blue forever.** 🐹
