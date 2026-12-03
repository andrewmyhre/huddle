// Command huddle-client-check runs the Go client end to end against a
// running huddle-go and prints PASS or FAIL for each step (IMM-2291). It is
// the contract check of docs/cutover.md: the calls acme-app's huddle dialect
// makes, in the shape it makes them, plus Watch.
//
// It talks to whatever HUDDLE_URL names, with a real project token, and
// makes a real (short) model call, so it is run by a person against dev or
// prod and never by CI. Its test (main_test.go) runs it against an httptest
// fake only.
//
// Environment:
//
//	HUDDLE_URL            base URL, no path (required)
//	HUDDLE_TOKEN          project token, hgo_... (required; never printed)
//	HUDDLE_PROJECT        project id or slug (required; an id is safest)
//	HUDDLE_PROVIDER       provider id or name (optional; else the project default)
//	HUDDLE_MODEL          model id on that provider (optional; else the default's)
//	HUDDLE_WAIT_TIMEOUT   how long to wait for a reply (default 3m)
//	HUDDLE_WATCH_TIMEOUT  how long Watch may run (default 20s)
//	HUDDLE_HEADERS        extra request headers, "Name=value;Name2=value2"
//	                      (for example a Cloudflare Access service token)
//
// Flag -restart makes it pause after the send so the API can be restarted
// while the turn is in flight; see docs/cutover.md.
//
// Exit status: 0 when every step passed, 1 when any failed, 2 for a bad
// configuration (nothing was sent).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/andrewmyhre/huddle/client"
)

// The structured shape acme-app's huddle dialect asks for when a prompt has
// none (internal/modelbackend/huddle.go in acme-app): one required string.
const textSchema = `{"type":"object","properties":{"text":{"type":"string"}},"required":["text"],"additionalProperties":false}`

const (
	shortPrompt = "This is a connectivity check. Put the single word ok in the \"text\" field of the structured output."
	// longPrompt keeps a turn running long enough to restart the API under it.
	longPrompt = "This is a connectivity check. Write about 300 words about a lighthouse keeper, and put all of it in the \"text\" field of the structured output."
)

type config struct {
	url, token, project, provider, model string
	headers                              [][2]string
	waitTimeout, watchTimeout            time.Duration
	restart                              bool
	// retryFor and retryEvery bound the retry of the recovery run's
	// providers and send steps, while the restarted API comes back.
	retryFor, retryEvery time.Duration
}

func main() {
	ctx, stop := signalContext()
	defer stop()
	os.Exit(run(ctx, os.Getenv, os.Args[1:], os.Stdout))
}

// run is main with its inputs passed in. It returns the exit status.
func run(ctx context.Context, getenv func(string) string, args []string, out io.Writer) int {
	cfg, err := loadConfig(getenv, args)
	if err != nil {
		fmt.Fprintln(out, "CONFIG", err)
		return 2
	}
	opts := []client.Option{client.WithToken(cfg.token)}
	for _, h := range cfg.headers {
		opts = append(opts, client.WithHeader(h[0], h[1]))
	}
	c := client.New(cfg.url, &http.Client{Timeout: time.Minute}, opts...)
	r := &reporter{out: out}

	fmt.Fprintf(out, "huddle-client-check: %s project %s (token not shown)\n", cfg.url, cfg.project)
	if cfg.restart {
		checkRestart(ctx, c, cfg, r)
	} else {
		checkNormal(ctx, c, cfg, r)
	}
	return r.finish()
}

func loadConfig(getenv func(string) string, args []string) (config, error) {
	var cfg config
	fs := flag.NewFlagSet("huddle-client-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.BoolVar(&cfg.restart, "restart", false, "pause after the send so the API can be restarted mid-turn")
	if err := fs.Parse(args); err != nil {
		return cfg, err
	}
	cfg.retryFor, cfg.retryEvery = time.Minute, 3*time.Second
	// The two overrides exist for the tests; docs/cutover.md does not use them.
	cfg.url = strings.TrimRight(strings.TrimSpace(getenv("HUDDLE_URL")), "/")
	cfg.token = strings.TrimSpace(getenv("HUDDLE_TOKEN"))
	cfg.project = strings.TrimSpace(getenv("HUDDLE_PROJECT"))
	cfg.provider = strings.TrimSpace(getenv("HUDDLE_PROVIDER"))
	cfg.model = strings.TrimSpace(getenv("HUDDLE_MODEL"))
	var missing []string
	for _, v := range [][2]string{{"HUDDLE_URL", cfg.url}, {"HUDDLE_TOKEN", cfg.token}, {"HUDDLE_PROJECT", cfg.project}} {
		if v[1] == "" {
			missing = append(missing, v[0])
		}
	}
	if len(missing) > 0 {
		return cfg, fmt.Errorf("set %s", strings.Join(missing, ", "))
	}
	if !strings.HasPrefix(cfg.url, "http://") && !strings.HasPrefix(cfg.url, "https://") {
		return cfg, errors.New("HUDDLE_URL must start with http:// or https://")
	}
	var err error
	if cfg.waitTimeout, err = duration(getenv, "HUDDLE_WAIT_TIMEOUT", 3*time.Minute); err != nil {
		return cfg, err
	}
	if cfg.watchTimeout, err = duration(getenv, "HUDDLE_WATCH_TIMEOUT", 20*time.Second); err != nil {
		return cfg, err
	}
	if cfg.retryFor, err = duration(getenv, "HUDDLE_RETRY_FOR", cfg.retryFor); err != nil {
		return cfg, err
	}
	if cfg.retryEvery, err = duration(getenv, "HUDDLE_RETRY_EVERY", cfg.retryEvery); err != nil {
		return cfg, err
	}
	for _, kv := range strings.Split(getenv("HUDDLE_HEADERS"), ";") {
		if strings.TrimSpace(kv) == "" {
			continue
		}
		k, v, ok := strings.Cut(kv, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return cfg, errors.New(`HUDDLE_HEADERS must be "Name=value;Name2=value2"`)
		}
		cfg.headers = append(cfg.headers, [2]string{strings.TrimSpace(k), strings.TrimSpace(v)})
	}
	return cfg, nil
}

func duration(getenv func(string) string, name string, def time.Duration) (time.Duration, error) {
	s := strings.TrimSpace(getenv(name))
	if s == "" {
		return def, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration such as 90s", name)
	}
	return d, nil
}

// reporter prints one PASS, FAIL or NOTE line per step and counts failures.
type reporter struct {
	out    io.Writer
	failed int
}

func (r *reporter) pass(step, format string, a ...any) {
	fmt.Fprintf(r.out, "PASS  %-12s %s\n", step, fmt.Sprintf(format, a...))
}

func (r *reporter) fail(step, format string, a ...any) {
	r.failed++
	fmt.Fprintf(r.out, "FAIL  %-12s %s\n", step, fmt.Sprintf(format, a...))
}

func (r *reporter) note(format string, a ...any) {
	fmt.Fprintf(r.out, "NOTE  %s\n", fmt.Sprintf(format, a...))
}

func (r *reporter) finish() int {
	if r.failed > 0 {
		fmt.Fprintf(r.out, "RESULT: FAIL (%d step(s) failed)\n", r.failed)
		return 1
	}
	fmt.Fprintln(r.out, "RESULT: PASS")
	return 0
}

// checkNormal is the contract check: providers, send, wait, structured
// value, read back, watch.
func checkNormal(ctx context.Context, c *client.Client, cfg config, r *reporter) {
	req, ok := providersStep(ctx, c, cfg, r, shortPrompt, false)
	if !ok {
		return
	}
	sent, ok := sendStep(ctx, c, cfg, r, req, false)
	if !ok {
		return
	}
	m, ok := waitStep(ctx, c, cfg, r, sent)
	if ok {
		structuredStep(r, m)
	}
	readBackStep(ctx, c, cfg, r, sent)
	watchStep(ctx, c, cfg, r, sent)
}

// checkRestart sends a long turn, asks for the API to be restarted, and
// requires a NAMED outcome for that turn and a clean send afterwards.
func checkRestart(ctx context.Context, c *client.Client, cfg config, r *reporter) {
	req, ok := providersStep(ctx, c, cfg, r, longPrompt, false)
	if !ok {
		return
	}
	sent, ok := sendStep(ctx, c, cfg, r, req, false)
	if !ok {
		return
	}
	r.note("RESTART THE API NOW (see docs/cutover.md, step 6). Waiting up to %s for the turn to settle.", cfg.waitTimeout)
	start := time.Now()
	wctx, cancel := context.WithTimeout(ctx, cfg.waitTimeout)
	_, err := c.WaitForReply(wctx, cfg.project, sent.SessionID, sent.PromptID)
	cancel()
	var failed *client.TurnFailedError
	var ended *client.SessionEndedError
	switch {
	case err == nil:
		r.pass("interrupted", "the turn completed after %s; it finished before the restart reached it, so rerun and restart sooner to see an interruption", since(start))
	case errors.As(err, &failed):
		r.pass("interrupted", "the turn ended with a named failure after %s: %s", since(start), failed.Error())
	case errors.As(err, &ended):
		r.pass("interrupted", "the session ended with a named status after %s: %s", since(start), ended.Error())
	default:
		r.fail("interrupted", "no named outcome after %s: %v", since(start), err)
	}
	// The API should be back (the owner waits for the rollout), but its
	// first calls can still fail, so this run's providers and send retry
	// for a bounded time. Everything else is a single attempt.
	short, ok := providersStep(ctx, c, cfg, r, shortPrompt, true)
	if !ok {
		return
	}
	again, ok := sendStep(ctx, c, cfg, r, short, true)
	if !ok {
		return
	}
	if m, ok := waitStep(ctx, c, cfg, r, again); ok {
		structuredStep(r, m)
	}
}

// providersStep lists the project's providers (the call acme-app's seal-time
// check made) and builds the send request, naming the provider from the
// environment or, failing that, the project default.
func providersStep(ctx context.Context, c *client.Client, cfg config, r *reporter, prompt string, retrying bool) (client.SendMessageRequest, bool) {
	var zero client.SendMessageRequest
	var pp *client.ProjectProviders
	err := attempt(ctx, cfg, retrying, func() (err error) {
		pp, err = c.ListProjectProviders(ctx, cfg.project)
		return err
	})
	if err != nil {
		r.fail("providers", "%v", err)
		return zero, false
	}
	if len(pp.Providers) == 0 {
		r.fail("providers", "the project may use no provider; add one to the project in the organization first")
		return zero, false
	}
	b := client.NewMessage().WithMessage(prompt).WithOutputSchema(textSchema).SingleReply().Unattended()
	switch {
	case cfg.provider != "":
		b = b.WithProvider(&client.Provider{ID: cfg.provider, Model: cfg.model})
		r.pass("providers", "%d provider(s); using %s", len(pp.Providers), cfg.provider)
	case pp.DefaultProvider != nil:
		p := pp.DefaultProvider
		if cfg.model != "" {
			p = &client.Provider{ID: p.ID, Model: cfg.model}
		}
		b = b.WithProvider(p)
		r.pass("providers", "%d provider(s); using the project default %s / %s", len(pp.Providers), p.ID, p.Model)
	default:
		r.fail("providers", "%d provider(s) but the project has no default; set HUDDLE_PROVIDER and HUDDLE_MODEL", len(pp.Providers))
		return zero, false
	}
	req, err := b.Build()
	if err != nil {
		r.fail("providers", "building the message: %v", err)
		return zero, false
	}
	return req, true
}

func sendStep(ctx context.Context, c *client.Client, cfg config, r *reporter, req client.SendMessageRequest, retrying bool) (*client.SendMessageResponse, bool) {
	var sent *client.SendMessageResponse
	err := attempt(ctx, cfg, retrying, func() (err error) {
		sent, err = c.SendMessage(ctx, cfg.project, req)
		return err
	})
	if err != nil {
		r.fail("send", "%v", err)
		return nil, false
	}
	r.pass("send", "session %s, prompt %s, queued=%t", sent.SessionID, sent.PromptID, sent.Queued)
	return sent, true
}

func waitStep(ctx context.Context, c *client.Client, cfg config, r *reporter, sent *client.SendMessageResponse) (*client.SessionMessage, bool) {
	start := time.Now()
	wctx, cancel := context.WithTimeout(ctx, cfg.waitTimeout)
	defer cancel()
	m, err := c.WaitForReply(wctx, cfg.project, sent.SessionID, sent.PromptID)
	if err != nil {
		r.fail("wait", "after %s: %v", since(start), err)
		return nil, false
	}
	r.pass("wait", "the turn completed in %s", since(start))
	return m, true
}

// structuredStep checks what acme-app reads: the structured value, with a
// non-empty "text", and never the reply.
func structuredStep(r *reporter, m *client.SessionMessage) {
	value := strings.TrimSpace(string(m.StructuredOutput))
	if value == "" || value == "null" {
		r.fail("structured", "the turn completed with no structured output (acme-app refuses such a turn)")
		return
	}
	var w struct {
		Text *string `json:"text"`
	}
	if err := json.Unmarshal(m.StructuredOutput, &w); err != nil || w.Text == nil {
		r.fail("structured", `the structured output has no "text" string: %.80s`, value)
		return
	}
	if strings.TrimSpace(*w.Text) == "" {
		r.fail("structured", `the "text" field is empty`)
		return
	}
	r.pass("structured", "text is %d character(s)", len(*w.Text))
}

func readBackStep(ctx context.Context, c *client.Client, cfg config, r *reporter, sent *client.SendMessageResponse) {
	d, err := c.GetSession(ctx, cfg.project, sent.SessionID)
	if err != nil {
		r.fail("read-back", "%v", err)
		return
	}
	for _, m := range d.Messages {
		if m.PromptID == sent.PromptID {
			r.pass("read-back", "session status %q, message %d completed=%t", d.Session.Status, m.N, m.CompletedAt != nil)
			return
		}
	}
	r.fail("read-back", "the session holds no message with prompt %s", sent.PromptID)
}

// watchStep watches the session briefly: it passes when events arrive and
// the message's turn completed successfully in them.
func watchStep(ctx context.Context, c *client.Client, cfg config, r *reporter, sent *client.SendMessageResponse) {
	wctx, cancel := context.WithTimeout(ctx, cfg.watchTimeout)
	defer cancel()
	var events int
	var done, ok bool
	err := c.Watch(wctx, cfg.project, sent.SessionID, client.Handlers{
		Any: func(client.Event) error { events++; return nil },
		TurnCompleted: func(t client.TurnCompleted) error {
			// A kind's handler that stops the watch runs before Any, so
			// this event is counted here.
			if t.PromptID == sent.PromptID {
				events++
				done, ok = true, t.Success
				return client.StopWatch
			}
			return nil
		},
	})
	switch {
	case err != nil:
		r.fail("watch", "after %d event(s): %v", events, err)
	case events == 0:
		r.fail("watch", "no events were delivered")
	case !done:
		r.fail("watch", "%d event(s) but none was this message's turn completing", events)
	case !ok:
		r.fail("watch", "%d event(s); the turn completed but not successfully", events)
	default:
		r.pass("watch", "%d event(s), ending at the turn completing", events)
	}
}

func since(t time.Time) time.Duration { return time.Since(t).Round(100 * time.Millisecond) }

// attempt runs call once, or, when retrying, again every cfg.retryEvery for
// up to cfg.retryFor after the first failure, returning the last error.
func attempt(ctx context.Context, cfg config, retrying bool, call func() error) error {
	err := call()
	if !retrying {
		return err
	}
	deadline := time.Now().Add(cfg.retryFor)
	for err != nil && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(cfg.retryEvery):
		}
		err = call()
	}
	return err
}
