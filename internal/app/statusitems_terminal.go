package app

// terminalRunningCount is replaced when the terminal package is wired.
var terminalRunningCount = func() int { return 0 }

// setTerminalRunningCount is called from registerOptional once terminal is available.
func setTerminalRunningCount(fn func() int) { terminalRunningCount = fn }
