// Command huddle-go runs the huddle-go API server.
//
//	huddle-go serve [--addr :8080] [--log-level info]
//	huddle-go openapi > ui/openapi.json
//
// The command tree, configuration, connections, migrations, enforcer,
// sign-in and serving are go-web-base core's (app.NewRootCmd); this package
// supplies what is huddle-go's: the role graph, its settings, its routes and
// Guard, and the hub and the runs it serves beside the listener (wiring.go).
// Configuration is read from HUDDLE_* environment variables (HUDDLE_ADDR,
// HUDDLE_LOG_LEVEL and the rest); a flag set on the command line wins over
// the environment.
package main

import (
	"os"

	"github.com/spf13/cobra"

	"github.com/andrewmyhre/go-web-base/core/app"
)

func main() {
	if err := newRootCmd().Execute(); err != nil {
		// Cobra has already printed the error.
		os.Exit(1)
	}
}

// newRootCmd is core's root command over huddle-go's options, with serve
// refusing a bad configuration before it connects to anything.
func newRootCmd() *cobra.Command {
	w := newWiring()
	root := app.NewRootCmd(w.options())
	w.refuseBadConfig(root)
	return root
}
