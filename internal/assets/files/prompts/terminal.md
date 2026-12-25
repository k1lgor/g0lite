persistent shell per session, default 0, starts in cwd (bash on Unix, PowerShell on Windows); max 4 shells at once
g0lite commands: $G0LITE <name> [args] in bash; & $env:G0LITE <name> [args] in PowerShell (session id: $G0LITE_SESSION / $env:G0LITE_SESSION)
batch related steps; keep session 0 for sequential calls; use sessions 1-3 only for calls running in parallel in the same reply (at most 4 shells total)
sample large inputs, compute in shell, filter output
if running use same session, omit command to wait
never send a key as command: send keys alone with input (e.g. input "\u0003" for Ctrl+C); reset replaces the shell and kills its command
if a session is busy, wait, send input, or reset it; do not open a new session for a sequential command (idle sessions above 0 are closed when the turn ends)
background notifies on completion, ends with agent; detach (nohup / Start-Process) to outlive it
