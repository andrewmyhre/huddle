package main

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/go-web-base/core/app"
	"github.com/andrewmyhre/huddle/server"
)

// newRouter is the router the route tests build by hand: core's router over
// d's stores, with the Guard and the bearer middleware configured from d as
// wiring.build does, and every operation registerRoutes registers. Core's
// own built-ins (health, sign-in, logout) are not on it; app.OpenAPISpec and
// the serve tests cover those.
func newRouter(d deps) (*server.Router, error) {
	router := server.NewRouter(serviceName, version)
	if d.sessions != nil {
		router.WithAuth(d.sessions, d.authorizer)
	}
	configureAccess(router.Access, d)
	if err := registerRoutes(router, d); err != nil {
		return nil, err
	}
	return router, nil
}

// openAPISpec is what `huddle-go openapi` prints.
func openAPISpec() ([]byte, error) {
	return app.OpenAPISpec(newWiring().options())
}

// specOnlyStore stands in for the session store: it is never called.
type specOnlyStore struct{}

func (specOnlyStore) Create(context.Context, time.Duration, map[string]string) (string, error) {
	return "", errSpecOnly
}
func (specOnlyStore) Get(context.Context, string) (map[string]string, error) { return nil, errSpecOnly }
func (specOnlyStore) Take(context.Context, string) (map[string]string, error) {
	return nil, errSpecOnly
}
func (specOnlyStore) Delete(context.Context, string) error { return errSpecOnly }

// specOnlyRouter is newRouter over the stand-in stores the openapi command
// uses: every route huddle-go registers, none of core's built-ins.
func specOnlyRouter(t *testing.T) *server.Router {
	t.Helper()
	router, err := newRouter(specDeps(app.Deps{Sessions: specOnlyStore{}}))
	if err != nil {
		t.Fatal(err)
	}
	return router
}

// declared is a wiring whose settings core has declared and resolved from the
// environment: defaults, then env on top.
func declared(t *testing.T, env map[string]string) *wiring {
	t.Helper()
	cleanEnv(t)
	for k, v := range env {
		t.Setenv(k, v)
	}
	w := newWiring()
	app.NewRootCmd(w.options()) // declares the settings on a fresh Viper
	return w
}

// buildWith runs wiring.build as core does under serve: over the Deps core
// built, with the given settings in the environment. A nil Log is replaced,
// since a nil Log is how build knows it is under the openapi command.
func buildWith(t *testing.T, env map[string]string, cd app.Deps) *wiring {
	t.Helper()
	w := declared(t, env)
	if cd.Log == nil {
		cd.Log = zap.NewNop()
	}
	w.build(cd)
	return w
}
