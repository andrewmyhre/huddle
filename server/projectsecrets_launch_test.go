package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The launch half of project secrets (IMM-2461): a session's harness
// gets its project's secrets as env vars, the server's own values win, the
// names travel in HUDDLE_SECRET_NAMES, and every value is scrubbed from
// what the session stores, serves and logs, whatever its name.

// secretOpener is SessionAPI.projectSecrets over a map a test edits.
type secretOpener struct {
	mu    sync.Mutex
	env   map[string]string
	err   error
	calls []string
}

func (o *secretOpener) open(_ context.Context, project pgtype.UUID) (map[string]string, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.calls = append(o.calls, uuidString(project))
	if o.err != nil {
		return nil, o.err
	}
	out := make(map[string]string, len(o.env))
	for k, v := range o.env {
		out[k] = v
	}
	return out, nil
}

func (o *secretOpener) set(env map[string]string, err error) {
	o.mu.Lock()
	o.env, o.err = env, err
	o.mu.Unlock()
}

// echoSecrets has the rig's harness put each value the opener holds now in
// a message and in a tool's input before each answer, as an agent that
// printed its environment would.
func echoSecrets(rig *convAPIRig, o *secretOpener) {
	answer := rig.plan.answer
	rig.launcher.mu.Lock()
	rig.launcher.onPrompt = func(s *fakeLabSession, promptID string) {
		o.mu.Lock()
		var values []string
		for _, v := range o.env {
			values = append(values, v)
		}
		o.mu.Unlock()
		for _, value := range values {
			s.send(agentEvent("main", rig.plan.next(), &harnessv1.Message{Text: "TV_URL=" + value}))
			s.send(agentEvent("main", rig.plan.next(), &harnessv1.ToolStarted{ToolCallId: promptID + "-env", Name: "Bash",
				InputJson: `{"command":"curl ` + value + `"}`, InputSummary: `{"command":"curl ` + value + `"}`}))
		}
		answer(s, promptID)
	}
	rig.launcher.mu.Unlock()
}

// TestSessionLaunchGetsProjectSecrets: a create launches with the
// project's secrets in its env, a name the server sets keeps the server's
// value, HUDDLE_SECRET_NAMES names exactly the delivered ones, and the
// value, under a name no credential pattern matches, appears nowhere the
// session stores, serves or logs. A resume opens them again, so a
// change applies from the next launch.
func TestSessionLaunchGetsProjectSecrets(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	opener := &secretOpener{env: map[string]string{
		"TV_URL":     secretValue,
		"MOVIES_KEY": "movies-0123456789",
		// The API refuses this name (validateSecretName); the launch
		// must still keep the server's value if one ever got through.
		"ANTHROPIC_API_KEY": "project-tries-to-override",
	}}
	rig.api.WithProjectSecrets(opener.open)
	echoSecrets(rig, opener)
	t.Cleanup(func() {
		rig.bodiesMu.Lock()
		all := strings.Join(rig.bodies, "\n")
		rig.bodiesMu.Unlock()
		for _, v := range []string{secretValue, "project-tries-to-override"} {
			for where, text := range map[string]string{"served": all, "stored": rig.db.everything(), "logged": rig.logs.String()} {
				if i := strings.Index(text, v); i >= 0 {
					t.Errorf("project secret %q was %s: ...%s...", v, where, text[max(0, i-200):min(len(text), i+100)])
				}
			}
		}
	})

	c := rig.create(t, "print your env")
	rig.waitTurns(t, c.ID, 1)
	sessions := rig.launcher.all()
	if len(sessions) != 1 {
		t.Fatalf("launched %d harnesses", len(sessions))
	}
	env := sessions[0].spec.Env
	if env["TV_URL"] != secretValue || env["MOVIES_KEY"] != "movies-0123456789" {
		t.Errorf("launch env is missing the project's secrets: TV_URL set %v, MOVIES_KEY set %v", env["TV_URL"] != "", env["MOVIES_KEY"] != "")
	}
	if env["ANTHROPIC_API_KEY"] != convSecret {
		t.Error("a project secret replaced the provider's credential")
	}
	if got := env[ProjectSecretNamesEnv]; got != "MOVIES_KEY,TV_URL" {
		t.Errorf("%s = %q, want MOVIES_KEY,TV_URL (not the overridden name)", ProjectSecretNamesEnv, got)
	}
	if env[SessionIDEnv] != c.ID {
		t.Error("the server's session id was lost")
	}
	// The served transcript has the redaction where the value was.
	waitUntil(t, "the redacted message served", func() bool {
		rec := rig.do(t, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID)+"?limit=1000", "")
		return strings.Contains(rec.Body.String(), "TV_URL="+labRedacted)
	})

	// The secrets change; the resume launches with the new set.
	rig.endIdle(t, c.ID, 0)
	opener.set(map[string]string{"LIDARR_URL": secretValue + "/lidarr"}, nil)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	sessions = rig.launcher.all()
	if len(sessions) != 2 {
		t.Fatalf("launched %d harnesses, want 2", len(sessions))
	}
	env = sessions[1].spec.Env
	if env["LIDARR_URL"] != secretValue+"/lidarr" || env["TV_URL"] != "" || env[ProjectSecretNamesEnv] != "LIDARR_URL" {
		t.Errorf("resume env: LIDARR_URL set %v, TV_URL set %v, names %q", env["LIDARR_URL"] != "", env["TV_URL"] != "", env[ProjectSecretNamesEnv])
	}
	opener.mu.Lock()
	calls := len(opener.calls)
	opener.mu.Unlock()
	if calls != 2 {
		t.Errorf("secrets opened %d times, want once per launch (2)", calls)
	}
}

// TestSessionLaunchWithoutSecrets: a project with none launches with
// no HUDDLE_SECRET_NAMES.
func TestSessionLaunchWithoutSecrets(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithProjectSecrets((&secretOpener{}).open)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if _, ok := rig.launcher.all()[0].spec.Env[ProjectSecretNamesEnv]; ok {
		t.Errorf("%s set with no secrets", ProjectSecretNamesEnv)
	}
}

// TestSessionLaunchRefusedWhenSecretsFail: secrets that cannot be read
// refuse the create with 503, and one that does not open with 409 naming
// it, and neither writes a session or launches a harness.
func TestSessionLaunchRefusedWhenSecretsFail(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		err  error
		code int
	}{
		"store down": {errors.New("store down"), http.StatusServiceUnavailable},
		"unopenable": {errSecretUnopenable{name: "TV_URL"}, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newConvAPIRig(t, nil)
			opener := &secretOpener{err: c.err}
			rig.api.WithProjectSecrets(opener.open)
			rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
			if rec.Code != c.code {
				t.Fatalf("create = %d, want %d: %s", rec.Code, c.code, rec.Body)
			}
			if name == "unopenable" && !strings.Contains(rec.Body.String(), "TV_URL") {
				t.Errorf("the 409 does not name the secret: %s", rec.Body)
			}
			if n := len(rig.launcher.all()); n != 0 {
				t.Errorf("launched %d harnesses", n)
			}
			rig.db.mu.Lock()
			n := len(rig.db.convs)
			rig.db.mu.Unlock()
			if n != 0 {
				t.Errorf("%d sessions written", n)
			}
		})
	}
}

// TestScrubberTakesEverySecret: the scrubber replaces each secret, a
// secret inside a longer one is replaced whole by the longer, a short or
// repeated one is left out, and with none it still drops NULs.
func TestScrubberTakesEverySecret(t *testing.T) {
	t.Parallel()
	// tv.media, a part of secretValue, comes first: replaced first, it
	// would leave the rest of secretValue in the text.
	s := newLabScrubber([]byte("tv.media"), []byte("provider-credential-1"), []byte(secretValue), []byte("short"), []byte(secretValue), nil)
	if len(s.secrets) != 3 {
		t.Fatalf("scrubber holds %d secrets, want 3 (short, repeated and empty left out)", len(s.secrets))
	}
	in := "a provider-credential-1 b " + secretValue + " c short d"
	if got, want := s.text(in), "a "+labRedacted+" b "+labRedacted+" c short d"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if got := s.text("at " + secretValue); strings.Contains(got, "7f3a9c41e2") {
		t.Errorf("the shorter secret cut the longer one: %q", got)
	}
	if got := string(s.json([]byte(`{"x":"` + secretValue + `"}`))); got != `{"x":"`+labRedacted+`"}` {
		t.Errorf("json = %s", got)
	}
	// A secret split by a zero-width space is still found, for the second
	// secret as for the first.
	split := strings.Replace(secretValue, "tv", "t\u200bv", 1)
	if got := s.text(split); strings.Contains(got, "8989") {
		t.Errorf("a split second secret survived: %q", got)
	}
	if got := newLabScrubber().text("a\x00b"); got != "ab" {
		t.Errorf("no secrets: %q, want the NUL dropped", got)
	}
}

// TestScrubberMergesOverlappingSecrets: two values that share bytes, where
// the text holds them overlapping, come out as one redaction with no tail
// of either left, in text and in JSON.
func TestScrubberMergesOverlappingSecrets(t *testing.T) {
	t.Parallel()
	first, second := "alpha-key-0123-shared", "0123-shared-tail-9876"
	s := newLabScrubber([]byte(first), []byte(second))
	in := "x alpha-key-0123-shared-tail-9876 y"
	if got, want := s.text(in), "x "+labRedacted+" y"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if got, want := string(s.json([]byte(`{"v":"`+in+`"}`))), `{"v":"x `+labRedacted+` y"}`; got != want {
		t.Errorf("json = %s, want %s", got, want)
	}
	// Apart, each is still its own redaction.
	if got, want := s.text(first+" and "+second), labRedacted+" and "+labRedacted; got != want {
		t.Errorf("apart = %q, want %q", got, want)
	}
}
