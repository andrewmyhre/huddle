// Package github is the GitHub integration (IMM-2980, ADR 0004 section 8): the
// Huddle GitHub App. The deployment holds the App itself (global level: its
// id, slug, private key and webhook secret); an organization holds only the
// installation that binds the App to a GitHub account (org level). The
// installation id and account login are server-set: only the install callback
// (IMM-2981) writes them, never a request.
package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/andrewmyhre/huddle/integrations"
)

// DefaultAPIBase is GitHub's REST API.
const DefaultAPIBase = "https://api.github.com"

const globalSchema = `{
 "type": "object",
 "required": ["app_id", "app_slug", "private_key", "webhook_secret"],
 "additionalProperties": false,
 "properties": {
  "app_id": {"type": "string", "title": "App ID", "pattern": "^[0-9]{1,18}$"},
  "app_slug": {"type": "string", "title": "App slug", "pattern": "^[A-Za-z0-9][A-Za-z0-9-]{0,99}$"},
  "api_base_url": {"type": "string", "title": "API base URL", "maxLength": 200},
  "web_base_url": {"type": "string", "title": "Web base URL (OAuth; default derived from the API base)", "maxLength": 200},
  "client_id": {"type": "string", "title": "OAuth client ID", "pattern": "^[A-Za-z0-9._-]{1,100}$"},
  "client_secret": {"type": "string", "title": "OAuth client secret", "writeOnly": true, "minLength": 8, "maxLength": 512},
  "private_key": {"type": "string", "title": "Private key (PEM)", "writeOnly": true, "maxLength": 8192},
  "webhook_secret": {"type": "string", "title": "Webhook secret", "writeOnly": true, "minLength": 16, "maxLength": 512},
  "repo_workspace_size": {"type": "string", "title": "Deprecated, ignored once Volumes has its builtin settings: set the repository workspace size in the Volumes integration", "pattern": "^[1-9][0-9]{0,5}(Mi|Gi|Ti)$"},
  "repo_workspace_class": {"type": "string", "title": "Deprecated, ignored once Volumes has its builtin settings: set the repository workspace class in the Volumes integration", "pattern": "^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$"}
 }
}`

const orgSchema = `{
 "type": "object",
 "additionalProperties": false,
 "properties": {
  "installation_id": {"type": "integer", "title": "Installation ID", "minimum": 1, "readOnly": true},
  "account_login": {"type": "string", "title": "GitHub account", "maxLength": 100, "readOnly": true},
  "account_type": {"type": "string", "title": "Account type", "enum": ["User", "Organization"], "readOnly": true},
  "suspended": {"type": "boolean", "title": "Installation suspended on GitHub", "readOnly": true}
 }
}`

var (
	appIDRe    = regexp.MustCompile(`^[0-9]{1,18}$`)
	clientIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

// GitHub is the integration. Build it with New and give it the deployment's
// global config with SetGlobal once that is loaded: the registry needs the
// integration before the global config can be read.
type GitHub struct {
	mu     sync.RWMutex
	global func() (integrations.Config, bool)
	// defaultSize and defaultClass are the install defaults (from the
	// environment) used when the global config sets no workspace value.
	defaultSize, defaultClass string
	hooks                     webhookSeams
}

// New returns the integration, with no global config yet (inert).
func New() *GitHub { return &GitHub{} }

// SetGlobal supplies the deployment's validated global config (for example
// GlobalConfig.Config bound to KindGitHub).
func (g *GitHub) SetGlobal(fn func() (integrations.Config, bool)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.global = fn
}

// SetRepoWorkspaceDefaults supplies the install defaults of a session's
// repository workspace (HUDDLE_REPO_WORKSPACE_SIZE and _CLASS, IMM-3134). The
// global config's repo_workspace_size and repo_workspace_class win when set.
// An empty size keeps DefaultRepoWorkspaceSize; an empty class is the cluster
// default class.
func (g *GitHub) SetRepoWorkspaceDefaults(size, class string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.defaultSize = strings.TrimSpace(size)
	g.defaultClass = strings.TrimSpace(class)
}

func (g *GitHub) App() (AppConfig, bool) {
	g.mu.RLock()
	fn := g.global
	g.mu.RUnlock()
	if fn == nil {
		return AppConfig{}, false
	}
	cfg, ok := fn()
	if !ok {
		return AppConfig{}, false
	}
	app, err := ParseGlobal(cfg)
	if err != nil {
		return AppConfig{}, false
	}
	return app, true
}

func (*GitHub) Kind() string { return integrations.KindGitHub }

func (*GitHub) Display() integrations.Display {
	return integrations.Display{
		Name:        "GitHub",
		Description: "Connect the organization's GitHub account through the Huddle GitHub App, so projects can follow repositories and pull requests.",
		Icon:        "github",
		DocsURL:     "https://docs.github.com/en/apps",
	}
}

func (*GitHub) Levels() []integrations.Level {
	return []integrations.Level{integrations.LevelGlobal, integrations.LevelOrg}
}

func (*GitHub) Schema(level integrations.Level) json.RawMessage {
	switch level {
	case integrations.LevelGlobal:
		return json.RawMessage(globalSchema)
	case integrations.LevelOrg:
		return json.RawMessage(orgSchema)
	}
	return nil
}

func (*GitHub) Requires() []integrations.Kind { return nil }

func (*GitHub) AuthModel() integrations.AuthModel { return integrations.AuthAppInstall }

// Validate applies the rules a schema cannot say. A message never carries a
// secret value.
func (*GitHub) Validate(_ context.Context, level integrations.Level, cfg integrations.Config) error {
	if level != integrations.LevelGlobal {
		return nil
	}
	_, err := ParseGlobal(cfg)
	return err
}

// ParseGlobal turns a global config into an AppConfig, checking that the
// private key is an RSA key and the API base URL is a plain http(s) URL.
func ParseGlobal(cfg integrations.Config) (AppConfig, error) {
	str := func(k string) string { s, _ := cfg.Public[k].(string); return strings.TrimSpace(s) }
	app := AppConfig{AppID: str("app_id"), Slug: str("app_slug"), APIBase: str("api_base_url"), WebhookSecret: cfg.Secrets["webhook_secret"]}
	if !appIDRe.MatchString(app.AppID) {
		return AppConfig{}, errors.New("app_id must be the App's numeric id")
	}
	if app.Slug == "" {
		return AppConfig{}, errors.New("app_slug is required")
	}
	if app.APIBase == "" {
		app.APIBase = DefaultAPIBase
	}
	u, err := url.Parse(app.APIBase)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return AppConfig{}, errors.New("api_base_url must be an http or https URL without credentials, query or fragment")
	}
	app.APIBase = strings.TrimRight(app.APIBase, "/")
	web, err := webBase(str("web_base_url"), app.APIBase)
	if err != nil {
		return AppConfig{}, err
	}
	app.WebBase = web
	app.ClientID, app.ClientSecret = str("client_id"), cfg.Secrets["client_secret"]
	if (app.ClientID == "") != (app.ClientSecret == "") {
		return AppConfig{}, errors.New("client_id and client_secret are set together (the install flow's ownership check needs both)")
	}
	if app.ClientID != "" && !clientIDRe.MatchString(app.ClientID) {
		return AppConfig{}, errors.New("client_id is not a valid OAuth client id")
	}
	if s := str("repo_workspace_size"); s != "" {
		if q, err := resource.ParseQuantity(s); err != nil || q.Sign() <= 0 || q.Cmp(resource.MustParse("1Ti")) > 0 {
			return AppConfig{}, errors.New("repo_workspace_size must be a positive quantity of at most 1Ti, such as 10Gi")
		}
	}
	key, err := parsePrivateKey(cfg.Secrets["private_key"])
	if err != nil {
		return AppConfig{}, err
	}
	app.Key = key
	if len(app.WebhookSecret) < 16 {
		return AppConfig{}, errors.New("webhook_secret must be at least 16 characters")
	}
	return app, nil
}

// DefaultRepoWorkspaceSize is the size of a session's repository workspace
// (IMM-3041) when the install setting is empty.
const DefaultRepoWorkspaceSize = "10Gi"

// RepoWorkspace is the install-level setting for a session's repository
// workspace: the claim's size (the install default, else DefaultRepoWorkspaceSize)
// and its storage class ("" is the cluster's default class). The global config
// wins over the install default from SetRepoWorkspaceDefaults. It reads the optional
// repo_workspace_size and repo_workspace_class of the global config, so it
// works whether or not the App itself is configured, and a value that is not
// usable falls back to the default rather than stopping a launch.
func (g *GitHub) RepoWorkspace() (size, class string) {
	size = DefaultRepoWorkspaceSize
	g.mu.RLock()
	fn := g.global
	defSize, defClass := g.defaultSize, g.defaultClass
	g.mu.RUnlock()
	if q, err := resource.ParseQuantity(defSize); err == nil && q.Sign() > 0 {
		size = defSize
	}
	class = defClass
	if fn == nil {
		return size, class
	}
	cfg, ok := fn()
	if !ok {
		return size, class
	}
	if s, _ := cfg.Public["repo_workspace_size"].(string); strings.TrimSpace(s) != "" {
		if q, err := resource.ParseQuantity(strings.TrimSpace(s)); err == nil && q.Sign() > 0 {
			size = strings.TrimSpace(s)
		}
	}
	if c, _ := cfg.Public["repo_workspace_class"].(string); strings.TrimSpace(c) != "" {
		class = strings.TrimSpace(c)
	}
	return size, class
}

// InstallURL is where an admin starts installing the App; the base without a
// state. The install flow uses InstallURLWithState.
func (a AppConfig) InstallURL() string {
	return "https://github.com/apps/" + url.PathEscape(a.Slug) + "/installations/new"
}

// Test reports whether the deployment's App is configured and, when the
// organization has an installation, whether GitHub still answers for it. The
// message names no secret.
func (g *GitHub) Test(ctx context.Context, h integrations.Host, cfg integrations.Config) (integrations.TestResult, error) {
	app, ok := g.App()
	if !ok {
		return integrations.TestResult{Message: "GitHub needs operator configuration: the App id, slug, private key and webhook secret are not set (or are invalid)."}, nil
	}
	id, ok := InstallationID(cfg.Public)
	if !ok {
		return integrations.TestResult{OK: true, Message: "The GitHub App is configured. Not installed yet."}, nil
	}
	var hc = h.HTTP()
	inst, err := NewClient(app, hc).Installation(ctx, id)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return integrations.TestResult{Message: "GitHub no longer has this installation: the App was uninstalled. Install it again."}, nil
	}
	if err != nil {
		return integrations.TestResult{Message: "GitHub did not confirm the installation: " + err.Error()}, nil
	}
	if inst.Suspended {
		return integrations.TestResult{Message: fmt.Sprintf("The installation on %s is suspended on GitHub. Unsuspend it there to use it.", inst.AccountLogin)}, nil
	}
	return integrations.TestResult{OK: true, Message: fmt.Sprintf("Installed on %s.", inst.AccountLogin)}, nil
}

// InstallationID reads the server-set installation id from an org config.
func InstallationID(public map[string]any) (int64, bool) {
	switch v := public["installation_id"].(type) {
	case float64:
		if v >= 1 && v == float64(int64(v)) {
			return int64(v), true
		}
	case int64:
		return v, v >= 1
	case int:
		return int64(v), v >= 1
	case json.Number:
		n, err := strconv.ParseInt(v.String(), 10, 64)
		return n, err == nil && n >= 1
	}
	return 0, false
}

// webBase is where GitHub's OAuth endpoints live: web_base_url when given,
// otherwise github.com for the public API, and for GitHub Enterprise Server the
// API base without its /api/v3 suffix. It is validated like the API base.
func webBase(explicit, apiBase string) (string, error) {
	base := explicit
	if base == "" {
		if apiBase == DefaultAPIBase {
			base = "https://github.com"
		} else {
			base = strings.TrimSuffix(apiBase, "/api/v3")
		}
	}
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("web_base_url must be an http or https URL without credentials, query or fragment")
	}
	return strings.TrimRight(base, "/"), nil
}
