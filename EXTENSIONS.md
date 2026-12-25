# Extensions and plugins

g0lite is tiny at the core and extensible at the edges. There are three layers:

1. **Native Go extensions** — hooks and registries compiled into the binary.
2. **Plugins** — metadata and data assets (`plugin.json`, `prompts/`, `skills/`, `tips.txt`) plus bundled compiled plugins, toggleable with `/plugins`.
3. **Runtime extensions** — child processes discovered from `<config root>/extensions/<name>/extension.json`, adding commands and tools without rebuilding.

## Native Go extensibility

- The `@extensible` / `@before` / `@after` / `@wrap` model lives in `internal/hook`; commands, tools, status items and model provider APIs have registries.
- Bundled extensions and the 13 bundled plugins are compiled in under the `g0lite/` namespace: `acp`, `pipe`, `anthropic`, `bedrock`, `codex`, `gemini`, `goal`, `heal`, `image`, `subagent`, `tips`, `transcript`, `update`.
- Config roots can still override prompts, skills, plugin metadata and plugin data assets.
- Python `.py` extensions and `install.py` are not executed at boot or install.

## Plugins on disk

A plugin is a folder `<config root>/plugins/<author>/<repo>/` with:

- `plugin.json` (`name`, `title`, `description`, `version`, `"g0lite": ">=0.1"`, optional dependencies),
- optional `prompts/` and `skills/` (with `SKILL.md`),
- optional `tips.txt`,
- optional extension data.

`/plugins` lists and toggles plugins; toggles apply after `/reload`. `g0lite plugins check <author/repo>` and `g0lite plugins install -y <author/repo>` inspect and install from GitHub.

## Runtime extensions

A runtime extension is a folder under `<config root>/extensions/<name>/` with `extension.json`. It is a child process (Go via `go run`, a compiled binary, or another language) that talks one JSON object per line on stdin/stdout. Dropping a new extension and running `/reload` (or restarting) registers its commands and tools — no g0lite rebuild.

```json
{
  "name": "new-extension",
  "command": ["go", "run", "main.go"],
  "commands": [{ "name": "new-extension", "description": "Run my extension" }],
  "tools": [{
    "name": "my_tool",
    "description": "Does X",
    "parameters": { "type": "object", "properties": { "x": { "type": "string" } } }
  }]
}
```

- The process runs with its working directory set to the extension folder. `command` is required; `commands`/`tools` may be omitted, in which case the `initialize` reply declares them.
- Protocol v1 (one JSON object per line):
  - `{"type":"initialize","id":1,"protocol":1,...}` → reply `{"id":1,"protocol":1,"commands":[...],"tools":[...]}` (echo `id`; `commands`/`tools` optional).
  - `{"type":"command","id":2,"name":"new-extension","args":"..."}` → `{"id":2,"output":"...","code":0}` or `{"id":2,"error":"..."}`.
  - `{"type":"tool","id":3,"name":"my_tool","args":{...}}` → `{"id":3,"text":"...","ok":true}` (`ok` true/false or null) or `{"id":3,"error":"..."}`.
  - Every reply must carry the request's `id`. Stray non-JSON output is ignored; stderr is kept for error messages.
- Loading: global/personal roots load automatically; a project's `.g0lite/extensions` loads only after the project is trusted; loaded plugin folders' `extensions/` also load. A closer config root wins by extension name. Set `"runtime_extensions": false` in `config.json` to turn the mechanism off, `"extensions": {"<name>": false}` to disable one, or `"enabled": false` in its manifest.
- Hooks are not exposed to runtime extensions yet; they provide commands and tools. Prompts/skills/tips remain static files in config roots or plugin folders.

## Bundled plugin highlights

- **subagent** — delegate parallel tasks (default max 3, `subagents.max` up to 16) to child g0lite agents with exclusive write scopes and one combined result.
- **goal** — persistent objective followed after each turn until it rests.
- **image** — show the model an image file, with refusal recovery.
- **pipe / acp** — structured JSON-line / Agent Client Protocol integration for editors and scripts.
- **providers** — Anthropic, Bedrock, Codex, Gemini presets and APIs.
- **transcript, tips, heal, update** — conversation view, tips, retry recovery and standalone-safe update notice.

## Developer contracts

See **[AGENTS.md](AGENTS.md)**, **[internal/AGENTS.md](internal/AGENTS.md)** and **[internal/bundled/AGENTS.md](internal/bundled/AGENTS.md)** for the binding hook targets, registry contracts and plugin rules.
