package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"
	"k8s.io/client-go/kubernetes"

	"github.com/andrewmyhre/go-web-base/core/app"
	"github.com/andrewmyhre/go-web-base/core/redis"
	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/server"
	"github.com/andrewmyhre/huddle/settings"
)

// cleanEnv blanks every HUDDLE_* setting, so a test sees defaults whatever
// the machine it runs on has set (core and viper treat a blank variable as
// unset), and gives serve free addresses for its two listeners.
func cleanEnv(t *testing.T) {
	t.Helper()
	for _, k := range append(append([]string{}, settings.CoreKeys...), settings.AppKeys...) {
		t.Setenv(settings.Env(k), "")
	}
	for _, k := range []string{"KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT"} {
		t.Setenv(k, "")
	}
	t.Setenv("HUDDLE_ADDR", freeAddr(t))
	t.Setenv("HUDDLE_HUB_LISTEN_ADDR", freeAddr(t))
	t.Setenv("HUDDLE_LOG_LEVEL", "error")
}

// runServe runs `huddle-go serve` in this process and returns what it
// returned; ctx ends the server.
func runServe(ctx context.Context, args ...string) error {
	root := newRootCmd()
	root.SetArgs(append([]string{"serve"}, args...))
	root.SilenceErrors = true
	return root.ExecuteContext(ctx)
}

func testStore(t *testing.T) *redis.Store {
	client := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1"})
	t.Cleanup(func() { _ = client.Close() })
	return redis.NewStore(client, "test:")
}

// TestOptionsAreCoresAndNameWhatHuddleHasAlwaysUsed: the service name on every
// log line, the cookies and Redis keys, the API prefix and the one built-in
// huddle-go replaces are what they were before core ran the server.
func TestOptionsAreCoresAndNameWhatHuddleHasAlwaysUsed(t *testing.T) {
	o := newWiring().options()
	if o.Name != "huddle-go" {
		t.Errorf("Name = %q, want huddle-go: it is the service field Grafana filters on", o.Name)
	}
	if o.EnvPrefix != "HUDDLE" || o.APIPrefix != "/api/v1" || !slices.Equal(o.SkipBuiltins, []string{"me"}) {
		t.Errorf("EnvPrefix %q, APIPrefix %q, SkipBuiltins %v; want HUDDLE, /api/v1, [me]", o.EnvPrefix, o.APIPrefix, o.SkipBuiltins)
	}
	names := coreserver.NewNames(o.Name, o.CookiePrefix)
	if names.SessionCookie != "huddle_session" || names.StateCookie != "huddle_oauth_state" ||
		server.SessionCookie != "huddle_session" || server.StateCookie != "huddle_oauth_state" {
		t.Errorf("cookies = %q and %q, want huddle_session and huddle_oauth_state", names.SessionCookie, names.StateCookie)
	}
	if o.PolicyWriteTimeout != 5*time.Second || len(o.Roles) == 0 || len(o.Resources) == 0 || o.Migrations == nil ||
		o.Guard == nil || o.SignIn == nil || o.OnSignedIn == nil || o.Routes == nil || o.Run == nil || len(o.Middleware) == 0 {
		t.Errorf("options are missing a hook: %+v", o)
	}
	if entries, err := fs.ReadDir(o.Migrations, "."); err != nil || len(entries) == 0 {
		t.Errorf("Options.Migrations holds no migration at its root: %v", err)
	}
}

// TestRunNeverStartsUnderOpenAPI: the hub, the sessions and
// the blocked-users refresh start only under serve. The openapi command
// registers every route over stand-in stores and must neither dial nor
// listen.
func TestRunNeverStartsUnderOpenAPI(t *testing.T) {
	o := newWiring().options()
	o.Run = func(context.Context, app.RunDeps) error {
		t.Error("Options.Run ran under the openapi command")
		return nil
	}
	if _, err := app.OpenAPISpec(o); err != nil {
		t.Fatal(err)
	}
}

func TestServeCommandHasConfigFlags(t *testing.T) {
	cmd, _, err := newRootCmd().Find([]string{"serve"})
	if err != nil || cmd.Name() != "serve" {
		t.Fatalf("serve subcommand not found: %v", err)
	}
	for _, name := range []string{"addr", "log-level", "redis-addr", "database-dsn", "admin-sub", "signup", "google-client-id", "google-redirect-uri"} {
		if cmd.Flags().Lookup(name) == nil {
			t.Errorf("serve has no --%s flag", name)
		}
	}
	for _, name := range []string{"redis-password", "google-client-secret", "credentials-key"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("serve has --%s: a secret must come from the environment only", name)
		}
	}
}

func TestOpenAPISpecDocumentsHealth(t *testing.T) {
	spec, err := openAPISpec()
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Info  struct{ Title string } `json:"info"`
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatalf("spec is not JSON: %v", err)
	}
	if doc.Info.Title != "huddle-go" || doc.Paths["/health"]["get"].OperationID != "get-health" ||
		doc.Paths[server.LogoutPath]["post"].OperationID != "auth-logout" {
		t.Fatalf("spec = %+v, want a huddle-go spec with get-health and auth-logout", doc)
	}
}

func TestNewRouterWithoutSessionsRegistersNothing(t *testing.T) {
	router, err := newRouter(deps{})
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}
	// Only the spec route, which the router itself serves; core serves
	// /health, and without a session store huddle-go registers nothing.
	for _, r := range router.Routes() {
		if r.Path != server.OpenAPIPath {
			t.Errorf("a router with no session store has route %s %s, want none", r.Method, r.Path)
		}
	}
}

func TestNewRouterWithSessionsServesMe(t *testing.T) {
	router, err := newRouter(deps{sessions: testStore(t)})
	if err != nil {
		t.Fatalf("newRouter: %v", err)
	}
	paths := map[string]bool{}
	for _, r := range router.Routes() {
		paths[r.Path] = true
	}
	if !paths[server.MePath] {
		t.Error("GET /api/v1/me is not registered although there is a session store")
	}
	if paths[server.AuthStartPath] || paths[server.AuthCallbackPath] || paths[server.LogoutPath] {
		t.Error("the sign-in routes are registered by huddle-go: they are core's")
	}
}

// TestServeRefusesBadConfigurationBeforeConnecting: the cross-field rules and
// what a database needs are checked before core dials anything. Every DSN
// and Redis address below points at nothing, so reaching a connection would
// fail with a different error naming it.
func TestServeRefusesBadConfigurationBeforeConnecting(t *testing.T) {
	const deadDSN = "postgres://huddle@127.0.0.1:1/none"
	for name, tc := range map[string]struct {
		env  map[string]string
		args []string
		want string
	}{
		"unknown signup mode":        {env: map[string]string{"HUDDLE_SIGNUP": "closed"}, want: "HUDDLE_SIGNUP"},
		"signup flag":                {args: []string{"--signup", "bogus"}, want: "HUDDLE_SIGNUP"},
		"permission timeout":         {env: map[string]string{"HUDDLE_PERMISSION_TIMEOUT": "1s"}, want: "HUDDLE_PERMISSION_TIMEOUT"},
		"start deadline":             {env: map[string]string{"HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE": "-1s"}, want: "HUDDLE_RUNTIME_KUBERNETES_START_DEADLINE"},
		"hub advertise without port": {env: map[string]string{"HUDDLE_HUB_ADVERTISE_ADDR": "hub.svc"}, want: "HUDDLE_HUB_ADVERTISE_ADDR"},
		"kubernetes needs advertise": {env: map[string]string{"HUDDLE_RUNTIME_DRIVER": "kubernetes"}, want: "HUDDLE_HUB_ADVERTISE_ADDR"},
		"bad boolean":                {env: map[string]string{"HUDDLE_VOLUMES_ENABLED": "yes please"}, want: "HUDDLE_VOLUMES_ENABLED"},
		"volumes without database":   {env: map[string]string{"HUDDLE_VOLUMES_ENABLED": "true"}, want: "HUDDLE_DATABASE_DSN"},
		"database without key": {
			env: map[string]string{"HUDDLE_DATABASE_DSN": deadDSN}, want: "HUDDLE_CREDENTIALS_KEY",
		},
		"database with a bad key": {
			env:  map[string]string{"HUDDLE_DATABASE_DSN": deadDSN, "HUDDLE_CREDENTIALS_KEY": "not base64 at all!"},
			want: "HUDDLE_CREDENTIALS_KEY",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cleanEnv(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			err := runServe(ctx, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("serve = %v, want a refusal naming %s", err, tc.want)
			}
			for _, dialled := range []string{"ping", "migrat", "connect to redis", "dial"} {
				if strings.Contains(err.Error(), dialled) {
					t.Fatalf("serve connected before refusing: %v", err)
				}
			}
			if strings.Contains(err.Error(), "not base64 at all") {
				t.Fatalf("serve quotes the credentials key: %v", err)
			}
		})
	}
}

// TestServeRefusesWhenThePlatformIsTooOld (IMM-3120): serve's PreRunE runs the
// platform gate, so a too-old platform stops serve before it connects to
// anything. Deleting the call in refuseBadConfig turns this red.
func TestServeRefusesWhenThePlatformIsTooOld(t *testing.T) {
	cleanEnv(t)
	old := inCluster
	defer func() { inCluster = old }()
	inCluster = func() (kubernetes.Interface, string, error) { return platformClient("0.1.0"), "huddle-go-dev", nil }
	t.Setenv("HUDDLE_PLATFORM_MIN_VERSION", "0.2.0")
	// Bounded: without the gate serve would start listening, and the test
	// must fail by assertion rather than hang.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	err := runServe(ctx)
	if err == nil || !strings.Contains(err.Error(), "0.2.0") || !strings.Contains(err.Error(), "0.1.0") {
		t.Fatalf("serve = %v, want a refusal naming both platform versions", err)
	}
}

// TestServeRefusesGoogleWithoutRedis: sign-in keeps its attempts and
// sessions in Redis, so it cannot run without it. Core refuses.
func TestServeRefusesGoogleWithoutRedis(t *testing.T) {
	cleanEnv(t)
	t.Setenv("HUDDLE_GOOGLE_CLIENT_ID", "id")
	t.Setenv("HUDDLE_GOOGLE_CLIENT_SECRET", "secret")
	t.Setenv("HUDDLE_GOOGLE_REDIRECT_URI", "https://huddle.test/auth/google/callback")
	err := runServe(t.Context())
	if err == nil || !strings.Contains(err.Error(), "HUDDLE_REDIS_ADDR") {
		t.Fatalf("serve = %v, want a refusal naming HUDDLE_REDIS_ADDR", err)
	}
}

// TestServeRefusesGoogleWithoutDatabase: sign-in refuses anyone without a
// role binding and the bindings live in Postgres, so with no database nobody
// could ever sign in. Core refuses before dialling anything.
func TestServeRefusesGoogleWithoutDatabase(t *testing.T) {
	cleanEnv(t)
	t.Setenv("HUDDLE_GOOGLE_CLIENT_ID", "id")
	t.Setenv("HUDDLE_GOOGLE_CLIENT_SECRET", "secret")
	t.Setenv("HUDDLE_GOOGLE_REDIRECT_URI", "https://huddle.test/auth/google/callback")
	t.Setenv("HUDDLE_REDIS_ADDR", "127.0.0.1:1")
	err := runServe(t.Context())
	if err == nil || !strings.Contains(err.Error(), "HUDDLE_DATABASE_DSN") {
		t.Fatalf("serve = %v, want a refusal naming HUDDLE_DATABASE_DSN", err)
	}
}

// TestServeDialsTheConfiguredRedis: serve hands HUDDLE_REDIS_ADDR to core's
// redis client, which pings before it returns, so an unreachable address is
// refused naming Redis.
func TestServeDialsTheConfiguredRedis(t *testing.T) {
	cleanEnv(t)
	t.Setenv("HUDDLE_REDIS_ADDR", "127.0.0.1:1")
	err := runServe(t.Context())
	if err == nil || !strings.Contains(err.Error(), "connect to redis") {
		t.Fatalf("serve to a dead address = %v, want a connect to redis error", err)
	}
}

// TestServeAnswersHealthAndEndsWithItsContext: the HTTP server core runs
// answers /health on the configured address, serves no other route without
// a session store, and returns nil once ctx ends.
func TestServeAnswersHealthAndEndsWithItsContext(t *testing.T) {
	cleanEnv(t)
	addr := os.Getenv("HUDDLE_ADDR")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runServe(ctx) }()

	var health struct{ Status string }
	deadline := time.Now().Add(10 * time.Second)
	for {
		resp, err := http.Get("http://" + addr + "/health")
		if err == nil {
			err = json.NewDecoder(resp.Body).Decode(&health)
			_ = resp.Body.Close()
			if err == nil && resp.StatusCode == http.StatusOK {
				break
			}
		}
		select {
		case err := <-done:
			t.Fatalf("serve returned %v before it answered /health", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("/health never answered: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if health.Status != "ok" {
		t.Errorf("GET /health = %+v, want status ok", health)
	}
	if resp, err := http.Get("http://" + addr + server.MePath); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET %s without a session store = %v, %v; want 404", server.MePath, resp, err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("serve = %v after ctx ended, want nil", err)
		}
	case <-time.After(hubStopTimeout + 10*time.Second):
		t.Fatal("serve did not return after ctx ended")
	}
	if c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond); err == nil {
		_ = c.Close()
		t.Error("the HTTP listener is still open after serve returned")
	}
}

// TestBuildFailureStopsServe: Guard cannot return an error, so wiring.build
// keeps it and Routes returns it. A failure there must refuse startup with
// that error, not serve.
func TestBuildFailureStopsServe(t *testing.T) {
	boom := errors.New("build failed")
	w := newWiring()
	w.buildErr = boom
	o := w.options()
	if err := o.Routes(nil, app.Deps{}); !errors.Is(err, boom) {
		t.Errorf("Routes = %v, want the build error", err)
	}
}

// TestCommittedOpenAPISpecIsCurrent is the first half of the UI client drift
// check. ui/openapi.json must be byte-for-byte what `huddle-go openapi`
// prints for the code in this commit; the UI's ui pipeline step then
// regenerates src/lib/api/openapi.d.ts from that file and fails on any
// difference. Together they keep the typed client equal to the API.
func TestCommittedOpenAPISpecIsCurrent(t *testing.T) {
	want, err := openAPISpec()
	if err != nil {
		t.Fatalf("openAPISpec: %v", err)
	}
	got, err := os.ReadFile("../../ui/openapi.json")
	if err != nil {
		t.Fatalf("read ui/openapi.json: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("ui/openapi.json is stale. Regenerate it and the client from ui/:\n\n  pnpm run generate\n\nwhich runs `go run ./cmd/huddle-go openapi > ui/openapi.json` and openapi-typescript.")
	}
}

// TestOpenAPISpecDocumentsMe pins what the UI depends on in the spec the
// openapi command prints: GET /api/v1/me with the user's id, name and avatar.
func TestOpenAPISpecDocumentsMe(t *testing.T) {
	spec, err := openAPISpec()
	if err != nil {
		t.Fatalf("openAPISpec: %v", err)
	}
	var doc struct {
		Paths map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
		Components struct {
			Schemas map[string]struct {
				Required []string `json:"required"`
			} `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(spec, &doc); err != nil {
		t.Fatalf("spec is not JSON: %v", err)
	}
	if got := doc.Paths[server.MePath]["get"].OperationID; got != "get-me" {
		t.Fatalf("spec GET /api/v1/me operationId = %q, want get-me", got)
	}
	req := doc.Components.Schemas["MeOutputBody"].Required
	for _, f := range []string{"id", "name", "email", "avatar"} {
		if !slices.Contains(req, f) {
			t.Errorf("MeOutputBody required = %v, missing %q", req, f)
		}
	}
	if !bytes.HasSuffix(spec, []byte("}\n")) {
		t.Errorf("spec does not end in a newline")
	}
}

// TestEveryRouteIsOnCoreWithItsScopeAndOnlyTokenRouteDeclared: the whole API
// is registered, every route's permission scope matches its path
// parameters (Register refuses one that does not), and every route a
// project token may call as well as a user (server.SignedInOrTokenRoutes) is
// registered and Authenticated, so the guard's token exception can never
// name a route that is not there or one that needs a role.
func TestEveryRouteIsOnCoreWithItsScopeAndOnlyTokenRouteDeclared(t *testing.T) {
	router := specOnlyRouter(t)
	byKey := map[string]server.RouteInfo{}
	for _, r := range router.Routes() {
		byKey[r.Method+" "+r.Path] = r
		hasProject := strings.Contains(r.Path, "{"+server.ProjectIDParam+"}")
		hasOrg := strings.Contains(r.Path, "{"+server.OrganizationIDParam+"}")
		if hasProject != server.IsProjectScoped(r.Permission) || hasOrg != server.IsOrganizationScoped(r.Permission) {
			t.Errorf("%s %s: scope of %v does not match the path", r.Method, r.Path, r.Permission)
		}
	}
	// 53 are huddle-go's own; core adds /health, logout and the two Google
	// redirects, which made the 57 this once counted.
	if len(byKey) < 53 {
		t.Fatalf("only %d routes registered, want the whole API", len(byKey))
	}
	for _, key := range server.SignedInOrTokenRoutes() {
		r, ok := byKey[key]
		if !ok || !r.Permission.IsAuthenticated() {
			t.Errorf("token route %q: registered %v, permission %v, want a registered Authenticated route", key, ok, r.Permission)
		}
	}
}

// TestDeployManifestsStillStartTheServer: the api container of dev and prod
// runs the image's ENTRYPOINT with args ["serve"] (no command), so the root
// command must still resolve exactly those args to serve, with nothing left
// over for it to reject; and the Dockerfile still builds the binary
// ENTRYPOINT names, from this package.
func TestDeployManifestsStillStartTheServer(t *testing.T) {
	// The app chart's api container (the same template renders dev and prod;
	// IMM-3126 removed the raw manifests). It holds template actions, so it is
	// read as text: the api container sets args ["serve"] and no command.
	data, err := os.ReadFile("../../charts/huddle/templates/api.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	i := strings.Index(text, "- name: api\n")
	if i < 0 {
		t.Fatal("charts/huddle/templates/api.yaml has no api container")
	}
	block := text[i:]
	if j := strings.Index(block[1:], "\n        - name: "); j >= 0 {
		block = block[:j+1]
	}
	if strings.Contains(block, "command:") {
		t.Error("the api container sets a command, want the image's ENTRYPOINT")
	}
	if !strings.Contains(block, `args: ["serve"]`) {
		t.Fatal(`the api container no longer sets args: ["serve"]`)
	}
	args := []string{"serve"}
	cmd, rest, err := newRootCmd().Find(args)
	if err != nil || cmd.Name() != "serve" || len(rest) != 0 {
		t.Errorf("api args %v resolve to %v with %v left over (%v), want serve with nothing left", args, cmd.Name(), rest, err)
	}
	if err := cmd.ValidateArgs(rest); err != nil {
		t.Errorf("api args %v: %v", args, err)
	}
	docker, err := os.ReadFile("../../deploy/api.Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"go build -trimpath -ldflags=\"-s -w\" -o /out/huddle-go ./cmd/huddle-go",
		"ENTRYPOINT [\"/usr/local/bin/huddle-go\"]", "CMD [\"serve\"]",
	} {
		if !strings.Contains(strings.Join(strings.Fields(string(docker)), " "), strings.Join(strings.Fields(want), " ")) {
			t.Errorf("deploy/api.Dockerfile no longer has %q", want)
		}
	}
}

// TestOrganizationRoutesAreTheInstallGuardedSet (IMM-2726): the guard answers
// 404 for the install organization's id on every route with {orgID}; the
// server package's table of them (installGuardedRoutes in
// server/install_organization_hidden_test.go, which this list copies) must equal the
// registry, so a new organization route cannot ship unchecked.
func TestOrganizationRoutesAreTheInstallGuardedSet(t *testing.T) {
	var got []string
	for _, r := range specOnlyRouter(t).Routes() {
		if strings.Contains(r.Path, "{"+server.OrganizationIDParam+"}") {
			got = append(got, r.Method+" "+r.Path)
		}
	}
	slices.Sort(got)
	if want := []string{
		"DELETE /api/v1/orgs/{orgID}",
		"DELETE /api/v1/orgs/{orgID}/bindings",
		"DELETE /api/v1/orgs/{orgID}/integrations/{kind}",
		"DELETE /api/v1/orgs/{orgID}/invitations/{invitationID}",
		"DELETE /api/v1/orgs/{orgID}/mcp-servers/{serverID}",
		"DELETE /api/v1/orgs/{orgID}/permission-rules/{ruleID}",
		"DELETE /api/v1/orgs/{orgID}/profiles/{profileID}",
		"DELETE /api/v1/orgs/{orgID}/providers/{providerID}",
		"DELETE /api/v1/orgs/{orgID}/skills/{skillID}",
		"DELETE /api/v1/orgs/{orgID}/tokens/{tokenID}",
		"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}",
		"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}/groups/{groupID}",
		"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}/links/{linkID}",
		"DELETE /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}",
		"GET /api/v1/orgs/{orgID}",
		"GET /api/v1/orgs/{orgID}/bindings",
		"GET /api/v1/orgs/{orgID}/email",
		"GET /api/v1/orgs/{orgID}/inherited-providers",
		"GET /api/v1/orgs/{orgID}/instructions",
		"GET /api/v1/orgs/{orgID}/integrations",
		"GET /api/v1/orgs/{orgID}/integrations/kinds",
		"GET /api/v1/orgs/{orgID}/integrations/{kind}",
		"GET /api/v1/orgs/{orgID}/invitations",
		"GET /api/v1/orgs/{orgID}/mcp-servers",
		"GET /api/v1/orgs/{orgID}/mcp-servers/{serverID}",
		"GET /api/v1/orgs/{orgID}/permission-mode",
		"GET /api/v1/orgs/{orgID}/permission-rules",
		"GET /api/v1/orgs/{orgID}/personal-mcp",
		"GET /api/v1/orgs/{orgID}/profiles",
		"GET /api/v1/orgs/{orgID}/profiles/{profileID}",
		"GET /api/v1/orgs/{orgID}/project-limit",
		"GET /api/v1/orgs/{orgID}/provider-default",
		"GET /api/v1/orgs/{orgID}/providers",
		"GET /api/v1/orgs/{orgID}/providers/{providerID}/models",
		"GET /api/v1/orgs/{orgID}/skills",
		"GET /api/v1/orgs/{orgID}/skills/{skillID}",
		"GET /api/v1/orgs/{orgID}/skills/{skillID}/bundle",
		"GET /api/v1/orgs/{orgID}/tokens",
		"GET /api/v1/orgs/{orgID}/workflow-step-options",
		"GET /api/v1/orgs/{orgID}/workflows",
		"GET /api/v1/orgs/{orgID}/workflows/{workflowID}",
		"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/export",
		"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/groups",
		"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/links",
		"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/steps",
		"GET /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}",
		"PATCH /api/v1/orgs/{orgID}",
		"PATCH /api/v1/orgs/{orgID}/mcp-servers/{serverID}",
		"PATCH /api/v1/orgs/{orgID}/mcp-servers/{serverID}/oauth-client",
		"PATCH /api/v1/orgs/{orgID}/providers/{providerID}",
		"PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}",
		"PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}/groups/{groupID}",
		"PATCH /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/{stepID}",
		"POST /api/v1/orgs/{orgID}/bindings",
		"POST /api/v1/orgs/{orgID}/email/test",
		"POST /api/v1/orgs/{orgID}/integrations/github/install",
		"POST /api/v1/orgs/{orgID}/invitations",
		"POST /api/v1/orgs/{orgID}/invitations/{invitationID}/resend",
		"POST /api/v1/orgs/{orgID}/mcp-servers",
		"POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/connect",
		"POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/disconnect",
		"POST /api/v1/orgs/{orgID}/mcp-servers/{serverID}/oauth/complete",
		"POST /api/v1/orgs/{orgID}/permission-rules",
		"POST /api/v1/orgs/{orgID}/profiles",
		"POST /api/v1/orgs/{orgID}/projects",
		"POST /api/v1/orgs/{orgID}/providers",
		"POST /api/v1/orgs/{orgID}/skills",
		"POST /api/v1/orgs/{orgID}/tokens",
		"POST /api/v1/orgs/{orgID}/tokens/{tokenID}/rotate",
		"POST /api/v1/orgs/{orgID}/workflows",
		"POST /api/v1/orgs/{orgID}/workflows/import",
		"POST /api/v1/orgs/{orgID}/workflows/{workflowID}/groups",
		"POST /api/v1/orgs/{orgID}/workflows/{workflowID}/links",
		"POST /api/v1/orgs/{orgID}/workflows/{workflowID}/steps",
		"PUT /api/v1/orgs/{orgID}/email",
		"PUT /api/v1/orgs/{orgID}/instructions",
		"PUT /api/v1/orgs/{orgID}/integrations/{kind}",
		"PUT /api/v1/orgs/{orgID}/permission-mode",
		"PUT /api/v1/orgs/{orgID}/personal-mcp",
		"PUT /api/v1/orgs/{orgID}/profiles/{profileID}",
		"PUT /api/v1/orgs/{orgID}/provider-default",
		"PUT /api/v1/orgs/{orgID}/skills/{skillID}/bundle",
		"PUT /api/v1/orgs/{orgID}/workflows/{workflowID}/steps/layout",
	}; !slices.Equal(got, want) {
		t.Errorf("organization routes = %v\nwant (server.installGuardedRoutes) %v", got, want)
	}
}
