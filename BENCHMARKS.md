# Benchmarks — real binaries, real prompts, Windows + WSL

Measured on **2026-12-25** using the actual **v0.1.1 release binaries** downloaded from GitHub Releases (checksums verified against `SHA256SUMS`), the **real configured model**, and four real prompts on both systems. No mock model, no synthetic memory numbers.

## Environment

| | Windows | Linux (WSL `kiri`) |
| --- | --- | --- |
| OS | Windows 10 22H2, build 19045.6466 | WSL2, kernel `6.18.58.1-microsoft-standard-WSL2`, x86_64 |
| Binary | `g0lite-windows-amd64.exe` | `g0lite-linux-amd64` |
| Binary size | **8.29 MB** (8,690,688 bytes) | **7.92 MB** (8,302,754 bytes) |
| SHA-256 | verified against release `SHA256SUMS` | verified against release `SHA256SUMS` |
| Model | configured real model `deepseek/deepseek-v4.1-flash-fast` | same real model/config through WSL |
| Shell for the terminal tool | PowerShell / ConPTY | bash / PTY |

The current local `-trimpath` development builds (without `-ldflags="-s -w"`) are 12.81 MB (Windows) and 12.44 MB (Linux); the release assets above are the stripped binaries end users download.

## Method

- Ran the real release binary with `--isolated pipe` against a temporary `G0LITE_HOME` (copied provider config, never touching the user's chats) in a temp working folder.
- **Warm-up:** one `g0lite info` call before timing to materialize embedded assets. Prompt timings are then from process start to the `done` event; “turn” time (ready → done) was 0.01–0.05 s shorter.
- **Memory:** process-tree sampler every 50 ms; Windows sums `WorkingSetSize` over the process tree, Linux sums `VmRSS` from `/proc` over the process tree (parent + shells + subagent children).
- **Idle:** session started with no prompt and stdin held open, sampled 2.5 s after boot.
- **Model latency is included** in wall times; network/model variance will move them run to run. Each prompt was run once per OS after the shared warm-up. All four prompts succeeded on both systems.

### Real prompts used (verbatim)

1. `pong` — "Reply with exactly one word: PONG"
2. `shell` — 'Use the terminal tool to run the command "echo bench-ok" and then reply with the command output only.'
3. `read` — "Use the terminal tool to read notes.txt in the current folder and reply with the build number only." (`notes.txt` contains build `1842`)
4. `subagent` — "Use the subagent tool with 3 read-only tasks in parallel. Task alpha reads alpha.txt, task beta reads beta.txt, task gamma reads gamma.txt in the current folder; each child must use its terminal to read its file and reply with the code word only. After the subagent tool returns, reply with all three code words separated by spaces."

## Idle memory

| System | Idle resident memory | Processes |
| --- | ---: | ---: |
| Windows 10 (session mode, no prompt) | **10.34 MB** | 1 |
| WSL2 Linux (session mode, no prompt) | **8.26 MB** | 1 |

## Real prompt results

### Windows 10 (release binary 8.29 MB)

| Prompt | Wall (spawn → done) | Peak process-tree memory | Peak processes | Verified result |
| --- | ---: | ---: | ---: | --- |
| `pong` | **0.91 s** | 19.79 MB | 1 | `PONG` |
| `shell` | **4.23 s** | 98.88 MB | 3 (g0lite + PowerShell + conhost) | `bench-ok` |
| `read` | **4.47 s** | 91.47 MB | 3 (g0lite + PowerShell + conhost) | `1842` |
| `subagent` (3 children, each reading via terminal) | **7.29 s** | **298.05 MB** | 10 (4 g0lite + 3 PowerShell + 3 conhost) | `ALPHA-11 BETA-22 GAMMA-33` |

### WSL2 Linux (release binary 7.92 MB)

| Prompt | Wall (spawn → done) | Peak process-tree memory | Peak processes | Verified result |
| --- | ---: | ---: | ---: | --- |
| `pong` | **0.83 s** | 14.64 MB | 1 | `PONG` |
| `shell` | **1.86 s** | 16.54 MB | 2 (g0lite + bash) | `bench-ok` |
| `read` | **2.16 s** | 17.08 MB | 2 (g0lite + bash) | `1842` |
| `subagent` (3 children, each reading via terminal) | **4.60 s** | **65.37 MB** | 7 (4 g0lite + 3 bash) | `ALPHA-11 BETA-22 GAMMA-33` |

All prompt runs created the expected chats (1 parent; 4 for the subagent prompt — parent + 3 isolated children) and left no stale g0lite/PowerShell processes afterward.

## What the numbers say

- **The binary is tiny:** 8.29 MB Windows / 7.92 MB Linux release asset; **10.34 MB / 8.26 MB idle resident memory**.
- **A one-word real prompt costs ~15–20 MB resident** for the g0lite process alone.
- **The terminal tool is cheap on Linux (bash adds ~2 MB) and expensive on Windows (PowerShell + conhost add ~70–80 MB).**
- **Three parallel subagents:** 4 g0lite processes + 3 shells — **65.37 MB total on Linux**, **298.05 MB total on Windows** where the three PowerShell instances dominate. Each g0lite child is a small native binary; the Windows shell stack is the cost.
- **Wall time is dominated by the real model API** (0.8–0.9 s for a one-word reply; 4–7 s for tool/subagent turns), not by g0lite startup (spawn-to-ready was ~0.02–0.05 s).

## Reproduce

On Windows or WSL, run the release binary against your own config in a temp working folder:

```sh
g0lite --isolated pipe
```

Send `{"message":"Reply with exactly one word: PONG"}` on stdin and measure until `{"done":true}` on stdout. For process memory on Windows, sum `WorkingSet64` over the `g0lite.exe` process tree; on Linux, sum `VmRSS` from `/proc/<pid>/status` over the process tree. The benchmark harness also captured the exact model/config from the user's real `config.json` (provider key copied only into a temporary home and deleted afterward).
