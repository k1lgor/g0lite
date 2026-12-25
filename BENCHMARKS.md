# Benchmarks — tiny by design

Measured on **Windows 10 22H2 (build 19045.6466) amd64, Go 1.27.5, g0lite v0.1.0** with the real `g0lite.exe`, a local mock model server and the TUI test harness. Memory values come from `GetProcessMemoryInfo` (`WorkingSetSize`, `PeakWorkingSetSize`, `PrivateUsage`) and are in **MiB** (1 MB = 1,048,576 bytes). Numbers vary slightly between runs.

## Binary size

| Binary | Bytes | Size |
| --- | ---: | ---: |
| `g0lite.exe` (default build, `-trimpath`) | 13,429,760 | **12.81 MB** |
| `g0lite-linux` (default build, `-trimpath`) | 13,042,024 | **12.44 MB** |
| `g0lite.exe` with `-ldflags="-s -w"` | 9,810,944 | **9.36 MB** |

One executable carries the TUI, 13 bundled plugins, prompts, skills, provider APIs, ConPTY/PTY backend and runtime extension support. No Python, no WSL, no cgo, no runtime.

## Process memory

| Scenario | Processes | Working set | Private commit |
| --- | --- | ---: | ---: |
| **Idle TUI** (no shell opened, no model call) | 1 × `g0lite` | **11.36 MB** | 46.88 MB |
| **Parent with 1 terminal shell** (session 0 idle) | `g0lite` 16.60 + PowerShell 60.74 + conhost 6.28 | **83.62 MB** | 96.71 MB |
| **3 read-only subagents running** | 4 × `g0lite` (15.24 – 17.44 each) | **64.11 MB** | 201.41 MB |
| **3 subagents, each with a terminal shell** | 4 × `g0lite` (~68.4) + 3 × PowerShell (~190.1) + 3 × conhost (~18.8) | **277.32 MB** | 351.60 MB |
| **After subagents finish** (TUI still open) | 1 × `g0lite` | **17.41 MB** | 51.56 MB |
| **After shell subagents finish** (TUI still open) | 1 × `g0lite` | **17.25 MB** | 51.53 MB |

### Per-process numbers

- **g0lite core:** 11.36 MB working set idle; 15.2–17.4 MB during tool/subagent work; peak per process 17.7 MB. After a subagent turn the parent settles around 17 MB, and all child `g0lite` processes and their shells are gone.
- **PowerShell dispatcher shell:** ~60–64 MB working set each (peak ~73 MB) plus ~6.3 MB conhost — this is the Windows shell's cost, not g0lite's.
- **Subagent children:** each is another g0lite process (~15–17 MB); the benchmark used the default cap of 3 concurrent children (`subagents.max` can raise it up to 16).

### What the numbers show

1. **The agent itself is tiny.** ~11 MB idle, ~17 MB busy, from a 12.8 MB native binary (9.4 MB stripped).
2. **Heavy numbers come from Windows tools.** PowerShell + conhost dominate whenever a shell is opened; three shell-using subagents carry four small g0lite processes and three Windows PowerShell instances.
3. **Memory is released.** Once subagents finish, children and their shells exit and the parent returns to ~17 MB while the TUI stays open.

Reproduce on Windows with any process viewer (`Get-Process g0lite,powershell,conhost | Select Id,ProcessName,WorkingSet64,PrivateMemorySize64,PeakWorkingSet64`) while exercising `g0lite`, `/terminals` and `subagent` tasks.
