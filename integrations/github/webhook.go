package github

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/integrations"
)

// The GitHub webhook (IMM-2982, ADR 0004 sections 4.1 and 8). The shared route
// (server.IntegrationEventsAPI) reads at most 1 MiB, calls Verify with no
// organization, routes the verified delivery to the organization whose
// server-set installation_id matches, claims X-GitHub-Delivery once, and calls
// Handle. This file is GitHub's half: the signature, the event types, and what
// each does.

// Seams of work that is not built yet. Each has a stub that does nothing, so
// the handler is complete and safe today and the later story only supplies an
// implementation.

// RepositoryLinks answers which projects of an organization follow a
// repository. repositoryID is GitHub's numeric id (0 when the payload had
// none): a link that stored an id routes only that repository, so a repository
// deleted and recreated under the same name does not reach the old link. IMM-2983 (project to repository association) implements it over
// project_integration_links (resource_kind "repository") and installs it with
// GitHub.WithRepositoryLinks in cmd/huddle-go/wiring.go, where the GitHub kind
// is built. repository is "owner/name" lowercased: GitHub names are case
// insensitive, so the association must store and compare them lowercased too.
// The stub returns no projects, so every pull request and check event is
// dropped until 2983 lands.
type RepositoryLinks interface {
	ProjectsForRepository(ctx context.Context, organizationID, repository string, repositoryID int64) ([]string, error)
}

// EventSink takes a normalised event for one linked project. The PR state
// story (IMM-2954) implements it and installs it with GitHub.WithEventSink.
// Delivery is at least once, so the sink must be idempotent on
// (Delivery, ProjectID). The stub discards.
type EventSink interface {
	RecordRepoEvent(ctx context.Context, ev RepoEvent) error
}

// InstallationStore changes the organization's installation through the
// server-set path (a request can never write it). It audits each change in the
// same transaction and reports whether anything changed. Both methods match
// on the installation id as well as the organization, so a late event about an
// installation the organization no longer holds does nothing.
type InstallationStore interface {
	// ClearInstallation unbinds the installation (deleted on GitHub).
	ClearInstallation(ctx context.Context, organizationID, installationID string) (bool, error)
	// SetSuspended flags or unflags the installation as suspended.
	SetSuspended(ctx context.Context, organizationID, installationID string, suspended bool) (bool, error)
}

// RepoEvent is a pull request or check event reduced to what Huddle keeps.
// It carries no title, body, author or comment: only identifiers and states.
type RepoEvent struct {
	OrganizationID string
	ProjectID      string
	Delivery       string // X-GitHub-Delivery, the idempotence key with ProjectID
	Type           string // pull_request, check_suite or check_run
	Action         string
	Repository     string // owner/name, lowercased
	RepositoryID   int64  // GitHub's numeric repository id; 0 when the payload has none
	PRNumber       int    // 0 when a check names no pull request
	HeadBranch     string
	HeadSHA        string
	State          string // pull request: open, closed or merged; check: status (queued, in_progress, completed)
	Conclusion     string // check only: success, failure, ... empty until completed
	CheckName      string // check_run only
	Draft          bool   // pull request only
	// HeadRepositoryID is the repository the head branch lives in (pull
	// request only; 0 when unknown, a deleted fork). It differs from
	// RepositoryID for a pull request from a fork.
	HeadRepositoryID int64
	// UpdatedAt is the pull request's own updated_at (pull_request only; zero
	// when the payload had none). A sink compares it to ignore an older event.
	UpdatedAt time.Time
}

type webhookSeams struct {
	mu    sync.RWMutex
	links RepositoryLinks
	sink  EventSink
	inst  InstallationStore
	log   *zap.Logger
}

func (g *GitHub) seams() (RepositoryLinks, EventSink, InstallationStore, *zap.Logger) {
	g.hooks.mu.RLock()
	defer g.hooks.mu.RUnlock()
	l, s, i, lg := g.hooks.links, g.hooks.sink, g.hooks.inst, g.hooks.log
	if l == nil {
		l = noLinks{}
	}
	if s == nil {
		s = discardSink{}
	}
	if lg == nil {
		lg = zap.NewNop()
	}
	return l, s, i, lg
}

// WithRepositoryLinks installs the repository association (IMM-2983).
func (g *GitHub) WithRepositoryLinks(l RepositoryLinks) *GitHub {
	g.hooks.mu.Lock()
	g.hooks.links = l
	g.hooks.mu.Unlock()
	return g
}

// WithEventSink installs the receiver of normalised events (IMM-2954).
func (g *GitHub) WithEventSink(s EventSink) *GitHub {
	g.hooks.mu.Lock()
	g.hooks.sink = s
	g.hooks.mu.Unlock()
	return g
}

// WithInstallations installs the store that clears or flags an installation.
func (g *GitHub) WithInstallations(i InstallationStore) *GitHub {
	g.hooks.mu.Lock()
	g.hooks.inst = i
	g.hooks.mu.Unlock()
	return g
}

// WithLogger sets the logger. A log line never carries a payload.
func (g *GitHub) WithLogger(l *zap.Logger) *GitHub {
	g.hooks.mu.Lock()
	g.hooks.log = l
	g.hooks.mu.Unlock()
	return g
}

type noLinks struct{}

func (noLinks) ProjectsForRepository(context.Context, string, string, int64) ([]string, error) {
	return nil, nil
}

type discardSink struct{}

func (discardSink) RecordRepoEvent(context.Context, RepoEvent) error { return nil }

// Headers GitHub sends.
const (
	headerSignature = "X-Hub-Signature-256"
	headerDelivery  = "X-GitHub-Delivery"
	headerEvent     = "X-GitHub-Event"
)

var (
	errBadSignature = errors.New("github webhook: signature missing or wrong")
	sigRe           = regexp.MustCompile(`^sha256=[0-9a-f]{64}$`)
	repoRe          = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}$`)
)

// VerifySignature reports whether header is the HMAC-SHA256 of body under
// secret, in GitHub's "sha256=<hex>" form. It never looks at body's content,
// only at its bytes, and compares in constant time.
func VerifySignature(secret string, body []byte, header string) bool {
	if secret == "" || !sigRe.MatchString(strings.ToLower(header)) {
		return false
	}
	got, err := hex.DecodeString(strings.ToLower(header)[len("sha256="):])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), got)
}

// Verify checks X-Hub-Signature-256 over the raw body with the deployment's
// webhook secret, before anything is parsed. cfg is ignored: the secret is the
// App's, not an organization's. Only a verified body is read, and only for the
// installation id that routes it. GitHub sends no timestamp, so a replay is
// recognised by the delivery id (the route's claim), not by age.
func (g *GitHub) Verify(r *http.Request, body []byte, _ integrations.Config) (integrations.Event, error) {
	app, ok := g.App()
	if !ok || !VerifySignature(app.WebhookSecret, body, r.Header.Get(headerSignature)) {
		return integrations.Event{}, errBadSignature
	}
	ev := integrations.Event{
		Kind:      integrations.KindGitHub,
		ReplayKey: r.Header.Get(headerDelivery),
		Type:      r.Header.Get(headerEvent),
		Payload:   body,
	}
	if ev.Type == "ping" {
		// An App's ping names no installation.
		ev.NoRoute = true
		return ev, nil
	}
	var p struct {
		Installation struct {
			ID json.Number `json:"id"`
		} `json:"installation"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return integrations.Event{}, errors.New("github webhook: body is not JSON")
	}
	if n, err := p.Installation.ID.Int64(); err == nil && n >= 1 {
		ev.ExternalID = strconv.FormatInt(n, 10)
	}
	return ev, nil
}

// Handle does a verified, routed delivery. It is idempotent: a clear or flag
// matches only a row that still needs it, and a sink is keyed by delivery.
// An event type it does not know is acknowledged and ignored.
func (g *GitHub) Handle(ctx context.Context, _ integrations.Host, ev integrations.Event) error {
	switch ev.Type {
	case "pull_request", "check_suite", "check_run":
		return g.handleRepoEvent(ctx, ev)
	case "installation":
		return g.handleInstallation(ctx, ev)
	case "repository":
		return g.handleRepository(ctx, ev)
	}
	_, _, _, log := g.seams()
	log.Debug("github webhook: event type ignored", zap.String("event", sanitize(ev.Type)))
	return nil
}

func sanitize(s string) string {
	if len(s) > 40 {
		s = s[:40]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e {
			return '?'
		}
		return r
	}, s)
}

type repoPayload struct {
	Action     string `json:"action"`
	Repository struct {
		ID       int64  `json:"id"`
		FullName string `json:"full_name"`
	} `json:"repository"`
	PullRequest struct {
		Number int    `json:"number"`
		State  string `json:"state"`
		Merged bool   `json:"merged"`
		Draft  bool   `json:"draft"`
		// UpdatedAt is RFC 3339; a value that does not parse is ignored.
		UpdatedAt string `json:"updated_at"`
		Head      struct {
			Ref  string `json:"ref"`
			SHA  string `json:"sha"`
			Repo struct {
				ID int64 `json:"id"`
			} `json:"repo"`
		} `json:"head"`
	} `json:"pull_request"`
	CheckSuite checkBody `json:"check_suite"`
	CheckRun   struct {
		checkBody
		Name  string `json:"name"`
		Suite struct {
			HeadBranch string `json:"head_branch"`
		} `json:"check_suite"`
	} `json:"check_run"`
}

type checkBody struct {
	HeadBranch   string `json:"head_branch"`
	HeadSHA      string `json:"head_sha"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// maxCheckPullRequests caps the fan-out of one check payload: GitHub lists the
// pull requests a commit belongs to, and each becomes an event per project.
const maxCheckPullRequests = 50

// normalise reduces a pull_request, check_suite or check_run payload. ok is
// false when it names no usable repository.
func normalise(typ string, payload []byte) ([]RepoEvent, bool, bool) {
	var p repoPayload
	if err := json.Unmarshal(payload, &p); err != nil || !validFullName(p.Repository.FullName) {
		return nil, false, false
	}
	base := RepoEvent{Type: typ, Action: clip(p.Action, 40), Repository: strings.ToLower(p.Repository.FullName), RepositoryID: p.Repository.ID}
	switch typ {
	case "pull_request":
		base.PRNumber = p.PullRequest.Number
		base.HeadBranch, base.HeadSHA = clip(p.PullRequest.Head.Ref, 255), clip(p.PullRequest.Head.SHA, 64)
		base.State = clip(p.PullRequest.State, 20)
		base.Draft = p.PullRequest.Draft
		base.HeadRepositoryID = p.PullRequest.Head.Repo.ID
		if t, err := time.Parse(time.RFC3339, p.PullRequest.UpdatedAt); err == nil {
			base.UpdatedAt = t.UTC()
		}
		if p.PullRequest.Merged {
			base.State = "merged"
		}
		return []RepoEvent{base}, true, false
	case "check_suite", "check_run":
		c := p.CheckSuite
		if typ == "check_run" {
			c = p.CheckRun.checkBody
			if c.HeadBranch == "" {
				c.HeadBranch = p.CheckRun.Suite.HeadBranch
			}
			base.CheckName = clip(p.CheckRun.Name, 100)
		}
		base.HeadBranch, base.HeadSHA = clip(c.HeadBranch, 255), clip(c.HeadSHA, 64)
		base.State, base.Conclusion = clip(c.Status, 20), clip(c.Conclusion, 30)
		var out []RepoEvent
		prs := c.PullRequests
		truncated := len(prs) > maxCheckPullRequests
		if truncated {
			prs = prs[:maxCheckPullRequests]
		}
		for _, pr := range prs {
			e := base
			e.PRNumber = pr.Number
			out = append(out, e)
		}
		if len(out) == 0 {
			out = append(out, base)
		}
		return out, true, truncated
	}
	return nil, false, false
}

func (g *GitHub) handleRepoEvent(ctx context.Context, ev integrations.Event) error {
	links, sink, _, log := g.seams()
	events, ok, truncated := normalise(ev.Type, ev.Payload)
	if !ok {
		log.Info("github webhook: event names no usable repository, dropped", zap.String("event", ev.Type))
		return nil
	}
	if truncated {
		log.Warn("github webhook: check names more pull requests than the cap, extra ones ignored", zap.String("event", ev.Type), zap.Int("cap", maxCheckPullRequests))
	}
	projects, err := links.ProjectsForRepository(ctx, ev.Org, events[0].Repository, events[0].RepositoryID)
	if err != nil {
		return err
	}
	if len(projects) == 0 {
		log.Debug("github webhook: repository not linked, dropped", zap.String("event", ev.Type))
		return nil
	}
	for _, project := range projects {
		for _, e := range events {
			e.OrganizationID, e.ProjectID, e.Delivery = ev.Org, project, ev.ReplayKey
			if err := sink.RecordRepoEvent(ctx, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (g *GitHub) handleInstallation(ctx context.Context, ev integrations.Event) error {
	_, _, inst, log := g.seams()
	var p struct {
		Action string `json:"action"`
	}
	if err := json.Unmarshal(ev.Payload, &p); err != nil {
		return nil
	}
	if inst == nil {
		log.Warn("github webhook: installation event with no installation store", zap.String("action", sanitize(p.Action)))
		return nil
	}
	var changed bool
	var err error
	switch p.Action {
	case "deleted":
		changed, err = inst.ClearInstallation(ctx, ev.Org, ev.ExternalID)
	case "suspend":
		changed, err = inst.SetSuspended(ctx, ev.Org, ev.ExternalID, true)
	case "unsuspend":
		changed, err = inst.SetSuspended(ctx, ev.Org, ev.ExternalID, false)
	default:
		return nil
	}
	if err != nil {
		return err
	}
	log.Info("github installation event", zap.String("action", p.Action), zap.String("organization", ev.Org), zap.Bool("changed", changed))
	return nil
}
