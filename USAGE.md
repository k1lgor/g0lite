# Using g0lite

g0lite is a scrollback terminal agent: you talk to it in your terminal, and it works through one persistent shell tool (bash PTY on Unix, PowerShell ConPTY on Windows) plus any commands, tools and plugins that are loaded.

## Running

```sh
g0lite                     # interactive session in the current folder
g0lite help                # list all commands
g0lite info                # version, session, config roots, plugins, skills
g0lite <command> [args]    # run a command without opening the TUI
```

Every command works three ways:

- as `/name` inside a session,
- as `g0lite name` from a shell,
- forwarded to a running session with `--session=<id>` or `G0LITE_SESSION`.

Useful session commands include `/help`, `/model`, `/provider`, `/params`, `/reasoning`, `/context`, `/statusline`, `/verbosity`, `/goal`, `/wait`, `/terminals`, `/sessions`, `/title`, `/image`, `/init`, `/trust`, `/plugins`, `/reload`, `/cleanup`, `/exit` and `/cwd`. `/help` and the built-in `g0lite_docs` skill have the detailed list.

## Launch options

Launch options come before the command:

| Option | What it does |
| --- | --- |
| `--home <folder>` | Use another instance home instead of `~/.g0lite` |
| `--isolated` | Start a fresh isolated chat; settings and secrets live in the chat folder. Use with `message "task"` for a one-shot run that waits and prints the answer |
| `--config='{"model":"..."}'` | Merge JSON settings for this process only (persisted when used with `--isolated`) |
| `--session=<id>` | Forward the command to a running session (an empty `--session=` runs locally and ignores the env) |

Example one-shot run:

```sh
g0lite --isolated --config='{"model":"deepseek-v4.1-flash"}' message "summarize this repo"
```

## Instance home and config roots

- **Instance home:** `G0LITE_HOME`, `--home <folder>` or `~/.g0lite`. Its installation root `<home>/app` is regenerated from embedded bundled assets at boot; edit config roots, not `app/`.
- **Global personal root:** `<home>/config/.g0lite` — settings, secrets, prompts, skills, plugins and per-folder personal roots.
- **Per-folder personal root:** `<home>/config/<folder path>/.g0lite` — `g0lite init personal` creates one for a folder.
- **Project root:** `<folder>/.g0lite`, used after the folder is trusted. `g0lite init` (or `/init`) creates and trusts it; `g0lite init <folder>` does the same for another folder.
- **Closest wins:** config roots closer to the working folder override farther ones; `config.json` and `.env` files are merged.

Create and trust a project config with:

```sh
g0lite init            # create and trust <cwd>/.g0lite (same as init shared)
g0lite init personal   # keep config under ~/.g0lite/config instead
g0lite trust off       # stop trusting the current project without deleting files
```

Project `.g0lite`, `AGENTS.md` and `.agents/skills` require trust; g0lite asks on start. Project runtime extensions under `.g0lite/extensions` load only after trust.

## Settings and secrets

- Settings live in `<config root>/config.json` as JSON, merged key by key with the closest root winning.
- Secrets live in `.env` files; `config.json` refers to them as `$NAME`.
- Commands save settings to the closest writable personal root; secrets normally go to the global root's `.env`.
- A running process keeps the settings it started with; other processes and hand edits apply after `/reload` or restart.

Environment variables include `G0LITE_HOME`, `G0LITE_SESSION`, `G0LITE` (launcher path exported to shells) and provider keys referenced from `.env` or `config.json`.

## Plugins

Thirteen bundled plugins ship compiled in under the `g0lite/` namespace: `acp`, `pipe`, `anthropic`, `bedrock`, `codex`, `gemini`, `goal`, `heal`, `image`, `subagent`, `tips`, `transcript`, `update`.

- `plugins` lists plugins and their state; `plugins on|off <name>` toggles one (applies after `/reload`).
- `plugins check <author/repo>` shows a GitHub plugin and its dependencies; `plugins install -y <author/repo>` installs it.
- Plugin folders live under `<config root>/plugins/<author>/<repo>/` with `plugin.json`, optional `prompts/`, `skills/`, `tips.txt` and extension data.
- Python `.py` extensions and `install.py` are never executed.

## Terminal sessions

The model's main tool is a persistent shell per session number:

- Session `0` is the default and persistent.
- Sessions `1–3` are for parallel calls in the same reply. At most **4 shells** stay open per g0lite process (session 0 plus up to three parallel shells); idle sessions above `0` close when a turn ends, and opening a new shell at the cap evicts the oldest idle extra.
- On Windows every shell runs in a Job Object so its PowerShell tree dies with the shell, including detached children.

## Subagents

The bundled `subagent` tool delegates independent tasks to parallel child g0lite processes. `subagents.max` in `config.json` sets both the concurrent child limit and the maximum number of tasks in one `subagent` call — default **3**, allowed **1–16**:

```json
{"subagents": {"max": 5}}
```

Values above 16 clamp to 16. Changes apply after `/reload` or a restart. Each child uses ~15–17 MB plus any shell it opens, so raise it with memory in mind.

## Notes

- **One chat per process lifetime.** `/new`, `/clear`, `/resume`, `/reload` and `/cwd` restart the process; chat state is not reused.
- **No installer feed.** `update` is safe for a standalone binary: it has no installer or feed by default.
- **Platforms:** native Windows and Linux are verified end to end; macOS builds on the same POSIX PTY backend. Other Unix targets build, but their terminal backend reports unsupported until a PTY is added.
