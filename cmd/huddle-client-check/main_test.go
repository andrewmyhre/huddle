package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// These tests run the check against an httptest fake. Nothing here touches
// a real huddle-go, and the check itself is never run in CI.

const (
	testToken = "hgo_TESTONLYTOKENVALUE0123456789abcdefghijklmnop"
	base      = "/api/v1/projects/p1"
)

// fake is a huddle-go that answers the calls the check makes.
type fake struct {
	mu sync.Mutex
	// structured is the stored message's structured output ("" for none).
	structured string
	// failure, when set, makes the first session's turn fail with it.
	failure string
	// noDefault leaves the project without a default provider.
	noDefault bool
	// providersStatus, when non-zero, is the providers answer's status.
	providersStatus int
	// eventsEmpty makes the events page empty.
	eventsEmpty bool
	// noProviders lists no provider at all.
	noProviders bool
	// eventFails stores the turn's completion event as a failure.
	eventFails bool
	// eventOtherPrompt stores a completion for some other message.
	eventOtherPrompt bool
	// downFirst makes the providers and create calls answer 503 this many
	// times after the first session was created, as a restarting API does.
	downFirst, downSeen int
	// downCreate does the same for the create call alone.
	downCreate, downCreateSeen int

	sawAuth  []string
	creates  int
	requests []string
}

func (f *fake) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests = append(f.requests, r.Method+" "+r.URL.Path)
		if f.creates >= 1 && f.downCreateSeen < f.downCreate && r.Method == http.MethodPost && r.URL.Path == base+"/sessions" {
			f.downCreateSeen++
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":503,"detail":"starting"}`))
			return
		}
		if f.creates >= 1 && f.downSeen < f.downFirst && (r.URL.Path == base+"/providers" || (r.Method == http.MethodPost && r.URL.Path == base+"/sessions")) {
			f.downSeen++
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"status":503,"detail":"starting"}`))
			return
		}
		f.sawAuth = append(f.sawAuth, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == base+"/providers":
			if f.providersStatus != 0 {
				w.WriteHeader(f.providersStatus)
				_, _ = w.Write([]byte(`{"status":401,"detail":"unauthorized"}`))
				return
			}
			def := `{"provider_id":"prov-1","model":"qwen"}`
			if f.noDefault {
				def = `null`
			}
			if f.noProviders {
				_, _ = w.Write([]byte(`{"providers":[],"default":null}`))
				return
			}
			_, _ = w.Write([]byte(`{"providers":[{"id":"prov-1","name":"Llama.cpp","models":["qwen"]}],"default":` + def + `}`))
		case r.Method == http.MethodPost && r.URL.Path == base+"/sessions":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("create body: %v", err)
			}
			// The shape acme-app sends: single reply, unattended, structured.
			if body["single_reply"] != true || body["unattended"] != true || body["output_schema"] == nil {
				t.Errorf("create body = %v, want single_reply, unattended and output_schema", body)
			}
			f.creates++
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"session":` + f.conv("c"+itoa(f.creates)) + `,"message":` + f.msg(f.creates, false) + `,"replayed":false}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, base+"/sessions/") && strings.HasSuffix(r.URL.Path, "/events"):
			if f.eventsEmpty {
				_, _ = w.Write([]byte(`{"events":[],"next_after_seq":0}`))
				return
			}
			prompt := "pr" + itoa(f.creates)
			if f.eventOtherPrompt {
				prompt = "someone-else"
			}
			_, _ = w.Write([]byte(`{"events":[` + turnDone(t, 1, prompt, !f.eventFails) + `],"next_after_seq":1}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, base+"/sessions/"):
			id := strings.TrimPrefix(r.URL.Path, base+"/sessions/")
			n := f.creates
			_, _ = w.Write([]byte(`{"session":` + f.conv(id) + `,"messages":[` + f.msg(n, true) + `],"view":null}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"status":404,"detail":"no such route"}`))
		}
	})
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (f *fake) conv(id string) string {
	status := "stopped"
	if f.failure == "interrupted" {
		status = "interrupted"
	}
	return `{"id":"` + id + `","project_id":"p1","created_by":"token:x","title":"t","harness":"claude","provider_id":"prov-1","provider_name":"Llama.cpp","model":"qwen","status":"` + status +
		`","summary":null,"single_reply":true,"unattended":true,"created_at":"2026-11-17T10:00:00Z","updated_at":"2026-11-17T10:00:01Z"}`
}

// msg is message 1 of session n, open or completed. The first
// session's turn fails when f.failure is set.
func (f *fake) msg(n int, done bool) string {
	head := `{"n":1,"prompt_id":"pr` + itoa(n) + `","message":"m","sent_at":"2026-11-17T10:00:00Z","created_by":"token:x","queued":false,"consumed_at":null,"output_schema":{"type":"object"},"temperature":null,"fresh":false,"turn_id":null,"reply":"narration","error":null,"failure":null,`
	if !done {
		return head + `"completed_at":null,"success":null,"structured_output":null}`
	}
	if f.failure != "" && n == 1 {
		return strings.Replace(head, `"error":null,"failure":null`, `"error":"cut off","failure":"`+f.failure+`"`, 1) +
			`"completed_at":"2026-11-17T10:00:02Z","success":false,"structured_output":null}`
	}
	so := f.structured
	if so == "" {
		so = "null"
	}
	return head + `"completed_at":"2026-11-17T10:00:02Z","success":true,"structured_output":` + so + `}`
}

func turnDone(t *testing.T, seq int64, prompt string, ok bool) string {
	t.Helper()
	m := &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: &harnessv1.AgentEvent{
		AgentId: "main", Seq: uint64(seq), At: timestamppb.New(time.Date(2026, 11, 17, 10, 0, 2, 0, time.UTC)),
		Kind: &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: "t-" + prompt, PromptId: prompt, Success: ok}},
	}}}
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return `{"seq":` + itoa(int(seq)) + `,"received_at":"2026-11-17T10:00:02Z","kind":"turn_completed","event":` + string(body) + `}`
}

// check runs the program against f and returns its exit status and output.
func check(t *testing.T, f *fake, env map[string]string, args ...string) (int, string) {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	t.Cleanup(srv.Close)
	e := map[string]string{"HUDDLE_URL": srv.URL, "HUDDLE_TOKEN": testToken, "HUDDLE_PROJECT": "p1",
		"HUDDLE_WAIT_TIMEOUT": "10s", "HUDDLE_WATCH_TIMEOUT": "10s"}
	for k, v := range env {
		e[k] = v
	}
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := run(ctx, func(k string) string { return e[k] }, args, &out)
	return code, out.String()
}

func TestAllStepsPass(t *testing.T) {
	f := &fake{structured: `{"text":"ok"}`}
	code, out := check(t, f, nil)
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	for _, step := range []string{"providers", "send", "wait", "structured", "read-back", "watch"} {
		if !strings.Contains(out, "PASS  "+step) {
			t.Errorf("no PASS line for %s:\n%s", step, out)
		}
	}
	if !strings.Contains(out, "RESULT: PASS") || strings.Contains(out, "FAIL") {
		t.Errorf("want RESULT: PASS and no FAIL:\n%s", out)
	}
	for _, a := range f.sawAuth {
		if a != "Bearer "+testToken {
			t.Errorf("Authorization = %q, want the bearer token on every request", a)
		}
	}
	if strings.Contains(out, testToken) {
		t.Errorf("the token is in the output:\n%s", out)
	}
}

func TestMissingStructuredOutputFails(t *testing.T) {
	code, out := check(t, &fake{structured: ""}, nil)
	if code != 1 || !strings.Contains(out, "FAIL  structured   the turn completed with no structured output") {
		t.Fatalf("exit %d, want 1 with FAIL structured (no output):\n%s", code, out)
	}
	if !strings.Contains(out, "PASS  wait") || !strings.Contains(out, "RESULT: FAIL") {
		t.Errorf("the wait step should still pass and the result fail:\n%s", out)
	}
}

func TestEmptyTextFails(t *testing.T) {
	code, out := check(t, &fake{structured: `{"text":"  "}`}, nil)
	if code != 1 || !strings.Contains(out, "FAIL  structured") {
		t.Fatalf("exit %d, want 1 with FAIL structured:\n%s", code, out)
	}
}

func TestUnauthorizedStopsAtProviders(t *testing.T) {
	f := &fake{providersStatus: http.StatusUnauthorized}
	code, out := check(t, f, nil)
	if code != 1 || !strings.Contains(out, "FAIL  providers") {
		t.Fatalf("exit %d, want 1 with FAIL providers:\n%s", code, out)
	}
	if f.creates != 0 {
		t.Errorf("sent %d message(s) after the providers step failed, want none", f.creates)
	}
}

func TestNoDefaultProviderNeedsOne(t *testing.T) {
	code, out := check(t, &fake{noDefault: true, structured: `{"text":"ok"}`}, nil)
	if code != 1 || !strings.Contains(out, "no default") {
		t.Fatalf("exit %d, want 1 naming the missing default:\n%s", code, out)
	}
	code, out = check(t, &fake{noDefault: true, structured: `{"text":"ok"}`},
		map[string]string{"HUDDLE_PROVIDER": "prov-1", "HUDDLE_MODEL": "qwen"})
	if code != 0 {
		t.Fatalf("with HUDDLE_PROVIDER set, exit %d, want 0:\n%s", code, out)
	}
}

func TestNoProvidersFails(t *testing.T) {
	f := &fake{noProviders: true}
	code, out := check(t, f, nil)
	if code != 1 || !strings.Contains(out, "may use no provider") || f.creates != 0 {
		t.Fatalf("exit %d, creates %d, want 1 with FAIL providers and no send:\n%s", code, f.creates, out)
	}
}

func TestWatchedTurnThatFailedFails(t *testing.T) {
	code, out := check(t, &fake{structured: `{"text":"ok"}`, eventFails: true}, nil)
	if code != 1 || !strings.Contains(out, "FAIL  watch") || !strings.Contains(out, "not successfully") {
		t.Fatalf("exit %d, want 1 with FAIL watch (not successfully):\n%s", code, out)
	}
}

func TestWatchWithoutThisTurnFails(t *testing.T) {
	code, out := check(t, &fake{structured: `{"text":"ok"}`, eventOtherPrompt: true}, nil)
	if code != 1 || !strings.Contains(out, "none was this message's turn completing") {
		t.Fatalf("exit %d, want 1 with FAIL watch (none was this message's turn):\n%s", code, out)
	}
}

func TestWatchWithNoEventsFails(t *testing.T) {
	// The session is stopped, so Watch ends at once with nothing delivered.
	code, out := check(t, &fake{structured: `{"text":"ok"}`, eventsEmpty: true}, nil)
	if code != 1 || !strings.Contains(out, "FAIL  watch") {
		t.Fatalf("exit %d, want 1 with FAIL watch:\n%s", code, out)
	}
}

func TestRestartModeAcceptsANamedInterruptionThenRecovers(t *testing.T) {
	f := &fake{failure: "interrupted", structured: `{"text":"ok"}`}
	code, out := check(t, f, nil, "-restart")
	if code != 0 {
		t.Fatalf("exit %d, want 0:\n%s", code, out)
	}
	if !strings.Contains(out, "PASS  interrupted") || !strings.Contains(out, "(interrupted)") {
		t.Errorf("want a named interruption:\n%s", out)
	}
	if f.creates != 2 {
		t.Errorf("sent %d session(s), want the long turn and one recovery send", f.creates)
	}
	if !strings.Contains(out, "PASS  structured") {
		t.Errorf("the recovery run should pass structured:\n%s", out)
	}
}

func TestRestartRecoveryRetriesWhileTheAPIComesBack(t *testing.T) {
	f := &fake{failure: "interrupted", structured: `{"text":"ok"}`, downFirst: 3}
	code, out := check(t, f, map[string]string{"HUDDLE_RETRY_FOR": "5s", "HUDDLE_RETRY_EVERY": "10ms"}, "-restart")
	if code != 0 || f.downSeen != 3 {
		t.Fatalf("exit %d, 503s seen %d, want 0 and 3:\n%s", code, f.downSeen, out)
	}
	if !strings.Contains(out, "PASS  structured") {
		t.Errorf("the recovery run should pass:\n%s", out)
	}
}

func TestRestartRecoveryRetriesTheSend(t *testing.T) {
	f := &fake{failure: "interrupted", structured: `{"text":"ok"}`, downCreate: 2}
	code, out := check(t, f, map[string]string{"HUDDLE_RETRY_FOR": "5s", "HUDDLE_RETRY_EVERY": "10ms"}, "-restart")
	if code != 0 || f.downCreateSeen != 2 {
		t.Fatalf("exit %d, 503s seen %d, want 0 and 2:\n%s", code, f.downCreateSeen, out)
	}
}

func TestRestartRecoveryRetryIsBounded(t *testing.T) {
	f := &fake{failure: "interrupted", structured: `{"text":"ok"}`, downFirst: 1000}
	code, out := check(t, f, map[string]string{"HUDDLE_RETRY_FOR": "100ms", "HUDDLE_RETRY_EVERY": "10ms"}, "-restart")
	if code != 1 || !strings.Contains(out, "FAIL  providers") || strings.Contains(out, "RESULT: PASS") {
		t.Fatalf("exit %d, want 1 with FAIL providers:\n%s", code, out)
	}
	if f.downSeen >= 1000 {
		t.Errorf("retried %d times, want a bounded number", f.downSeen)
	}
}

func TestNormalRunDoesNotRetry(t *testing.T) {
	f := &fake{providersStatus: http.StatusServiceUnavailable}
	_, _ = check(t, f, map[string]string{"HUDDLE_RETRY_FOR": "5s", "HUDDLE_RETRY_EVERY": "10ms"})
	if n := len(f.requests); n != 1 {
		t.Errorf("made %d request(s), want 1: the retry is for the recovery run only", n)
	}
}

func TestRestartModeFailsWithoutANamedOutcome(t *testing.T) {
	// A short wait on a turn that never completes: no named outcome.
	f := &fake{structured: `{"text":"ok"}`}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == base+"/sessions/c1" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"session":` + strings.Replace(f.conv("c1"), `"stopped"`, `"running"`, 1) + `,"messages":[` + f.msg(1, false) + `],"view":null}`))
			return
		}
		f.handler(t).ServeHTTP(w, r)
	}))
	defer srv.Close()
	var out bytes.Buffer
	env := map[string]string{"HUDDLE_URL": srv.URL, "HUDDLE_TOKEN": testToken, "HUDDLE_PROJECT": "p1", "HUDDLE_WAIT_TIMEOUT": "300ms"}
	code := run(context.Background(), func(k string) string { return env[k] }, []string{"-restart"}, &out)
	if code != 1 || !strings.Contains(out.String(), "FAIL  interrupted") {
		t.Fatalf("exit %d, want 1 with FAIL interrupted:\n%s", code, out.String())
	}
}

func TestBadConfigSendsNothing(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no url":      {"HUDDLE_URL": ""},
		"no token":    {"HUDDLE_TOKEN": ""},
		"no project":  {"HUDDLE_PROJECT": ""},
		"bad scheme":  {"HUDDLE_URL": "ftp://x"},
		"bad timeout": {"HUDDLE_WAIT_TIMEOUT": "soon"},
		"bad header":  {"HUDDLE_HEADERS": "novalue"},
	} {
		f := &fake{}
		code, out := check(t, f, env)
		if code != 2 || !strings.HasPrefix(out, "CONFIG") {
			t.Errorf("%s: exit %d, want 2 with CONFIG:\n%s", name, code, out)
		}
		if len(f.requests) != 0 {
			t.Errorf("%s: sent %v, want nothing", name, f.requests)
		}
	}
}

func TestExtraHeadersAreSent(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("CF-Access-Client-Id")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":401}`))
	}))
	defer srv.Close()
	env := map[string]string{"HUDDLE_URL": srv.URL, "HUDDLE_TOKEN": testToken, "HUDDLE_PROJECT": "p1",
		"HUDDLE_HEADERS": "CF-Access-Client-Id=abc;CF-Access-Client-Secret=def"}
	var out bytes.Buffer
	run(context.Background(), func(k string) string { return env[k] }, nil, &out)
	if got != "abc" {
		t.Errorf("CF-Access-Client-Id = %q, want abc", got)
	}
	if strings.Contains(out.String(), "def") {
		t.Errorf("a header value is in the output:\n%s", out.String())
	}
}
