// Command g0lite is a pure-Go, cross-platform terminal coding agent.
package main

import (
	"os"

	"github.com/k1lgor/g0lite/internal/app"
)

func main() {
	os.Exit(app.Main())
}
