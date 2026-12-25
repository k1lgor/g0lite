**g0lite {{TAG}}** — a tiny, native terminal coding agent. Pure Go, one binary, zero Python.

## Highlights

- **Single native binary** for Windows, Linux and macOS (amd64 + arm64). No Python, no WSL, no cgo, no runtime dependencies.
- **One tool, the terminal**: persistent PowerShell ConPTY / bash PTY sessions, streamed replies, steering, compaction, goals, waits and background terminals.
- **Parallel subagents** with exclusive write scopes and one combined result (default 3, configurable up to 16 via `subagents.max`; recursive delegation impossible).
- **13 bundled plugins** (`acp`, `pipe`, `anthropic`, `bedrock`, `codex`, `gemini`, `goal`, `heal`, `image`, `subagent`, `tips`, `transcript`, `update`) plus drop-in runtime extensions over JSON lines.
- **Clean Windows cleanup**: PowerShell shells and subagent children run in kill-on-close Job Objects and do not outlive g0lite.

## Install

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

Both installers verify SHA-256 against `SHA256SUMS` and install **`g0lite`** and its short alias **`g0`**. To pin this release, set `G0LITE_VERSION={{TAG}}` before running the installer, or download the assets directly from this release.

## Changes

{{CHANGES}}

{{COMPARE}}

## SHA-256

```
{{SUMS}}
```

**Docs:** [README](https://github.com/k1lgor/g0lite#readme) · [Install](https://github.com/k1lgor/g0lite/blob/{{TAG}}/INSTALL.md) · [Benchmarks](https://github.com/k1lgor/g0lite/blob/{{TAG}}/BENCHMARKS.md)
