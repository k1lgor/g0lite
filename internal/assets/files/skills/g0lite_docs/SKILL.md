---
name: g0lite_docs
description: How g0lite works; control, configure, extend it from inside; its commands, showing yourself an image file, its docs. Read before changing, configuring or explaining g0lite.
---

# g0lite from the inside

You run inside g0lite. This file tells you how to control the running session and where to read more. Read the linked files only as far as the task needs.

## Commands

Every command the user types as `/name` you run with your terminal tool. The details of the shell differ by platform: the terminal tool runs bash on Unix and PowerShell on Windows:

```sh
$G0LITE <name> [arguments]                    # bash
& $env:G0LITE <name> [arguments]              # PowerShell
```

The examples below use the bash form; in PowerShell use `& $env:G0LITE` wherever they say `$G0LITE`, and `$env:G0LITE_SESSION` for `$G0LITE_SESSION`.

It runs inside this very session, which `$G0LITE_SESSION` names, and prints what the command wrote. A command that would ask the user something fails: give it arguments.

`$G0LITE help` lists all commands with their arguments. The ones you need most:

| Command | What it does |
| --- | --- |
| `help` | List all commands |
| `info` | What this g0lite is and what applies here: version, session, config roots with their paths, context files, plugins, skills. Start here when something is not as expected |
| `plugins`, `plugins on\|off <name>` | The plugins with their state and any problems; turn one on or off. It applies after `reload` |
| `plugins check <author/repo>`, `plugins install -y <author/repo>` | Show a plugin on GitHub with what it depends on; install it. Only when the user asked for the plugin |
| `image <absolute path>` | Show yourself an image file (png, jpg, jpeg, gif, webp). You get it right after the result of the tool call. The model must be able to see images |
| `title <text>` | Name this chat; shown in the status above the input |
| `context` | Context in use, its limits, and what takes how much |
| `model`, `provider`, `statusline`, `resume` | Without arguments: the current model, provider, status line, or the saved chats |
| `reasoning`, `reasoning <level>` | How much the model thinks: the level that is set, or set it: `default`, `none`, `minimal`, `low`, `medium`, `high`, `xhigh`, `max`. Not every model takes every level; a wrong one fails your next request, `default` takes it back |
| `params`, `params <path>=<value> ...` | What the model is sent with every request, or set it, see "Model parameters" below |
| `statusline <item> ...` | Show these status items in this order and turn the others off |
| `verbosity`, `verbosity <mode>` | How much of your tool calls the user sees: `minimal` none, `compact` a mark each, `default` the command, `preview` also the first lines of output |
| `stop`, `pause` | Interrupt your own turn now, or hold it once the running tools are done until the user lets it go on |
| `goal`, `goal <text>`, `goal finish \| fail \| pause` | The goal you are working on, if any: `goal` shows it, `goal <text>` sets one, and `finish`, `fail` or `pause` rests it as reached, unreachable, or to ask the user something |
| `wait <minutes>` | Pause after this batch of tools. Resume automatically or on a message. Background terminals already notify on completion |
| `cwd`, `cwd <path>` | The working directory of the session, or move the session to another one: g0lite reloads there, this chat goes on, and you are told the instructions that apply in the new place |
| `message [--queue] <text>` | Send a message into this conversation from outside, see "Messages from outside" below |
| `terminals`, `terminals kill <session> \| all` | Your terminal sessions that run a command, each with how long and what; end one or all, the one you call it from included: to end a session of yours use `reset`. Session 0 is the default persistent shell; sessions above 0 are only for parallel calls and idle ones close when a turn ends (at most 4 shells per process) |
| `sessions` | Ids of the running sessions |
| `update on \| off` | Whether a start looks for a newer release. `update`, `update check` and `update -y` report that a standalone binary is not managed by an installer: there is no feed or installer built in |
| `reload` | Restart g0lite so that changed extensions, skills and prompts are loaded. This chat goes on: the call returns a note that it was reloaded, your shell sessions are reset, and you continue your turn |

Refused while you are answering, as they would replace the conversation under your turn: `clear`, `new`, `resume <id>`, `compact`, `model <id>` and `provider <name>`. The user runs them between turns.

`exit` ends the session and your turn with it. Run it only when the user asked for it, and say first what will happen.

## Model parameters

`$G0LITE params` prints the parameters sent with every request to the current model, as JSON. Set them with `<path>=<value>`, several in one call; they apply from the next request, also within your turn:

```sh
$G0LITE params temperature=0.7                 # for the current model
$G0LITE params reasoning/effort=high           # a nested field: {"reasoning": {"effort": "high"}}
$G0LITE params temperature=                    # take it back
$G0LITE params providers/venice/body/top_p=0.9                          # for all models of a provider
$G0LITE params providers/openrouter/models/org/model-1.5/body/seed=7    # for another model
```

- Path parts are separated by `/`. A path that does not start with `providers/` is a parameter of the current model. In a full path the model id may hold slashes itself; it ends at `/body/`.
- A value is JSON (`0.7`, `true`, `'{"a": 1}'` in quotes), or plain text when it is not.
- The parameters of a model are merged over those of its provider. They are kept in `config.json` of the closest config root as `providers.<name>.body` and `providers.<name>.models.<model id>.body`.
- Names are the provider's own, nothing is checked: how much a model reasons is set with `reasoning <level>`, which knows the field of each provider. A parameter the provider does not take fails your next request with its error; take it back then.

The providers `anthropic` and `gemini` speak the APIs of Anthropic and Google themselves; every other one is reached over chat completions, and so is any endpoint that `config.json` names: `"providers": {"mine": {"url": "https://host/v1"}}`, with its key in `MINE_API_KEY` of the `.env`, or `"key": ""` when it needs none. The provider `codex` is a ChatGPT subscription: only the user can sign in, by choosing it in the `/provider` dialog.

## Messages from outside

`$G0LITE message <text>` puts a message into this conversation, marked as not typed by the user. While you are answering you get it behind the tool calls that run; with `--queue` only when your turn is done. While you are idle it starts a new turn.

Use it to be told of something you would otherwise have to keep checking: leave a script running that watches, and have it call you when there is news.

- Start every such message with a short prefix in square brackets that says what sends it and why, such as `[disk watch] /data is 95% full`, so that you know later, in a long conversation, why you are being called.
- Report what changed, not every check: each message costs a turn.
- The script ends when the call fails: the session is gone then.
- A script started plainly, or with `&`, lives as long as your shell sessions: until a reload, a new chat or the end of g0lite. Start it with `nohup <command> >/dev/null 2>&1 &` when it has to outlive those. After a reload the same call still reaches this chat.
- From a place that does not have your environment, such as cron, name the session and the command in full: the values of `$G0LITE` and `$G0LITE_SESSION`, as `<G0LITE> --session=<G0LITE_SESSION> message <text>`.

## Subagents

The `subagent` tool runs up to `subagents.max` tasks in parallel as child g0lite processes in the same folder (default 3, allowed 1-16; `{"subagents":{"max":5}}` in `config.json` sets 5). Each task is `{title, prompt, write?}`: set `write` to the files or folders (ending with `/`) only that subagent may modify, omit it for read-only, and never overlap scopes (the call is rejected). Children do not see this conversation or your shell state and cannot spawn subagents. The tool waits and returns one combined result to synthesize. `plugins off g0lite/subagent` turns the tool off.

## Documentation

The installation folder is `~/.g0lite/app` (or `$G0LITE_HOME/app`). It holds only prompts, skills and plugin data; the Go source is not copied there.

| Where | What it covers |
| --- | --- |
| `prompts/` | The prompts sent to the model: `system.md`, the sections of the system prompt, `compaction.md` and what follows a compaction, `tools.md`, `steer.md`; a plugin brings its own, as `goal` does |
| `skills/` | Skills like this one, each `skills/<name>/SKILL.md` |
| `plugins/g0lite/<plugin>/` | Bundled plugin metadata and data: `plugin.json`, `prompts/`, `skills/`, `tips.txt` |
| `README.md`, `INSTALL.md`, `USAGE.md`, `EXTENSIONS.md`, `ARCHITECTURE.md`, `BENCHMARKS.md` | In a g0lite source checkout (not installed): overview, build/install, usage/config, extensions, layout/status, size/memory benchmarks |
| `AGENTS.md`, `internal/AGENTS.md`, `internal/bundled/AGENTS.md` | In a source checkout: project rules and architecture, package/hook contracts, bundled plugin contracts |
| `internal/` | In a source checkout: the Go packages; doc comments describe the hook targets and contracts (start with `internal/app`, `internal/hook`, `internal/agent`, `internal/config`, `internal/terminal`, `internal/progress`) |

## Changing g0lite

- A config root is a folder named `.g0lite`. `info` lists the ones that apply here with their paths, closest first, and marks the one settings are saved to. The instance home is `~/.g0lite` (or `G0LITE_HOME`, or `--home <folder>`); its global config root `~/.g0lite/config/.g0lite` is created on first run. `init` creates a project root `.g0lite` in the working directory (with `extensions/` and `skills/`) and trusts that folder; `init <folder>` does it for another folder, and `init personal` puts it under the user's own `~/.g0lite/config/<path of a folder>/.g0lite` instead (not in the project). `init shared` is the same as `init`. In the home folder itself `init` uses the global root, and other forms are refused because `.g0lite` there is the instance home. The user's own roots live in `~/.g0lite/config`, which mirrors the file system. A project's `.g0lite` and `AGENTS.md` are used only after the user trusted the folder: they are asked at the start, never trust it for them. The closest root wins. Change things in a root of the user, or in the project's when it is meant for everyone, not in the installation.
- Extensions are native Go: bundled extensions and plugins are compiled into g0lite through `internal/hook` (`before`/`after`/`wrap`) and the command, tool, statusline and provider registries. Config roots still override prompts, skills, plugin metadata and data assets.
- Runtime extensions need no rebuild: a folder `<config root>/extensions/<name>/` with `extension.json` (`command` argv, optional `commands`/`tools`), usually `"command": ["go", "run", "main.go"]`, runs as a child process over one JSON object per line on stdin/stdout. g0lite sends `{"type":"initialize","id":N,"protocol":1,...}` (reply must echo `id`, optionally with `commands`/`tools`), then `{"type":"command","id":N,"name":"...","args":"..."}` → `{"id":N,"output":"...","code":0}` and `{"type":"tool","id":N,"name":"...","args":{...}}` → `{"id":N,"text":"...","ok":true}`; `"error"` in a reply fails the call. The process runs with its folder as cwd; its stderr is kept for errors. `"runtime_extensions": false` in `config.json` turns it off; `/reload` rescans. Hooks are not exposed to runtime extensions yet, and their code cannot import `g0lite/internal/...`.
- A skill is `skills/<name>/SKILL.md` with `name` and `description` between `---` lines at its start. Put it in a config root or, to share across agents, in `~/.agents` or a trusted project's `.agents`. Closest wins, g0lite's own first at the same level.
- A prompt is replaced by a file of the same name in `<config root>/prompts/`.
- Launch a separate process with `--config='{"model":"..."}'` for temporary overrides. `--isolated` saves overrides and edits in the chat’s `config.json` and secrets in its `.env`. Resume restores them. `/new` and `/clear` copy them into a fresh chat. `$G0LITE --isolated --config='{"model":"..."}' message "task"` waits for the child’s answer.
- Normally settings are in `<config root>/config.json`, secrets in the `.env` of the global root. Commands save to the user's own root, never into a project's `.g0lite`; edit that by hand when a setting is meant for everyone. A session reads the settings when it starts: a command changes them for the session it runs in at once, while a `config.json` edited by hand, or changed by another session, applies after `reload`.
- A plugin is a folder `plugins/<author>/<repo>/` with plugin.json, prompts, skills, tips and data assets; bundled plugins live under the `g0lite/` author. `plugins` lists them, `plugins on|off <name>` toggles one, `plugins check <author/repo>` shows a plugin on GitHub and its dependencies, `plugins install -y <author/repo>` installs it. Python extension code and `install.py` are not run by g0lite; a plugin brings configuration, prompts, skills and data assets.
- Changes take effect after `reload`.

## Working on g0lite itself

When the task is to change g0lite's own source, in a checkout of its repository:

- Never try your change in the g0lite you run in, and not with its state: `~/.g0lite` holds the user's config, keys and chats.
- The module is `github.com/k1lgor/g0lite`; build both names with `go build -trimpath -o g0lite ./cmd/g0lite` and `go build -trimpath -o g0 ./cmd/g0lite`, and run tests with `go test ./...` (they use temporary homes). End users install from GitHub Releases with `install.ps1` / `install.sh`, or with `go install github.com/k1lgor/g0lite/cmd/g0lite@latest`.
- Run a checkout build as an instance of its own, from the checkout folder, with its own `G0LITE_HOME` and without your session variable:

  ```sh
  env -u G0LITE_SESSION G0LITE_HOME=$PWD/tmp/home go run ./cmd/g0lite <command>   # bash
  ```

  In PowerShell:
  ```powershell
  Remove-Item Env:G0LITE_SESSION -ErrorAction SilentlyContinue; $env:G0LITE_HOME = "$PWD\tmp\home"; go run ./cmd/g0lite <command>
  ```

  `G0LITE_HOME` gives it its own state folder. Without removing `G0LITE_SESSION` the command would be sent to your own session and run by the installed code, not by the checkout.
- `$G0LITE` is the installed g0lite: use it to control your session, never to test the checkout.
