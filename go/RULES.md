# Port rules

Behavior the port must keep exactly, learned from corrections. Every agent prompt go-anything writes includes these rules. Edit them by hand, or add one with `go-anything rules --add`.

- g0lite is a pure-Go cross-platform binary: build and work on Unix and native Windows; never require Python, WSL, or cgo at runtime.
- Use g0lite's own names everywhere: `.g0lite` config roots, `G0LITE_HOME`, `G0LITE_*`, `G0LITE_SESSION`, `G0LITE`, prompt/skill text, header, and `g0lite/*` plugin namespace. No old A0 branding.
- Extensions are native Go (hook/command/tool/provider registries); bundled extensions and plugins are compiled in, config roots still override assets and load data plugins.
- Binary name is g0lite; version is g0lite's own 0.1.1.
