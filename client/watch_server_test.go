package client

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/timestamppb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// watchServer is a fake of the two endpoints Watch reads: the events
// pages and the session. Every field is read under mu.
type watchServer struct {
	mu sync.Mutex
	// events are stored events as JSON objects, in seq order.
	events []string
	// visible[i], when set, is how many events events call i may see
	// (repeating the last); unset, all are visible.
	visible []int
	// pageSize caps a page (0: no cap).
	pageSize int
	// overlap re-sends the event at after_seq at the head of each page, as
	// a server could, to prove Watch drops duplicates.
	overlap bool
	// eventErrs[i] and sessionErrs[i] are call i's error status (0: none).
	eventErrs, sessionErrs []int
	// statuses[i] is the session's status at session call i (repeating
	// the last); messages likewise its messages JSON.
	statuses []string
	messages []string
	// lost[i], when set, is whether the session's view at session call i
	// says its harness is lost (repeating the last); unset, there is no
	// view.
	lost []bool
	// opts are the client's options (WithLogger, say).
	opts []Option

	eventCalls, sessionCalls int
	// afterSeqs and limits are the after_seq and limit values asked for.
	afterSeqs []int64
	limits    []string
}

func (s *watchServer) client(t *testing.T) *Client {
	t.Helper()
	shortenWatch(t)
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	return New(srv.URL, nil, s.opts...)
}

// shortenWatch makes every Watch and retry wait a millisecond or so.
func shortenWatch(t *testing.T) {
	t.Helper()
	oldPoll, oldStatus, oldGrace := watchPollInterval, watchStatusEvery, watchReplyGrace
	oldFirst, oldMax, oldBudget := replyRetryFirst, replyRetryMax, replyRetryBudget
	watchPollInterval, watchStatusEvery, watchReplyGrace = time.Millisecond, 0, 50*time.Millisecond
	replyRetryFirst, replyRetryMax = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() {
		watchPollInterval, watchStatusEvery, watchReplyGrace = oldPoll, oldStatus, oldGrace
		replyRetryFirst, replyRetryMax, replyRetryBudget = oldFirst, oldMax, oldBudget
	})
}

func errorAnswer(w http.ResponseWriter, status int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"status":` + strconv.Itoa(status) + `,"detail":"down"}`))
}

func (s *watchServer) serve(w http.ResponseWriter, r *http.Request) {
	base := "/api/v1/projects/" + testProject + "/sessions/" + testConv
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == base+"/events":
		i := s.eventCalls
		s.eventCalls++
		if i < len(s.eventErrs) && s.eventErrs[i] != 0 {
			errorAnswer(w, s.eventErrs[i])
			return
		}
		after, _ := strconv.ParseInt(r.URL.Query().Get("after_seq"), 10, 64)
		s.afterSeqs = append(s.afterSeqs, after)
		s.limits = append(s.limits, r.URL.Query().Get("limit"))
		limit := 500 // the server's default
		if l, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil {
			limit = l
		}
		pageSize := limit
		if s.pageSize > 0 {
			pageSize = min(pageSize, s.pageSize)
		}
		n := len(s.events)
		if len(s.visible) > 0 {
			n = min(n, s.visible[min(i, len(s.visible)-1)])
		}
		var page []string
		next := after
		for _, e := range s.events[:n] {
			seq := seqOf(e)
			if seq < after || (seq == after && !s.overlap) {
				continue
			}
			if len(page) == pageSize {
				break
			}
			page = append(page, e)
			next = seq
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"events":[` + strings.Join(page, ",") + `],"next_after_seq":` + strconv.FormatInt(next, 10) + `}`))
	case r.Method == http.MethodGet && r.URL.Path == base:
		i := s.sessionCalls
		s.sessionCalls++
		if i < len(s.sessionErrs) && s.sessionErrs[i] != 0 {
			errorAnswer(w, s.sessionErrs[i])
			return
		}
		status := "running"
		if len(s.statuses) > 0 {
			status = s.statuses[min(i, len(s.statuses)-1)]
		}
		msgs := ""
		if len(s.messages) > 0 {
			msgs = s.messages[min(i, len(s.messages)-1)]
		}
		body := waitDetail(status, msgs)
		if len(s.lost) > 0 {
			view := `{"helloed":true,"harness_kind":"k","harness_version":"1","lost":` +
				strconv.FormatBool(s.lost[min(i, len(s.lost)-1)]) + `,"gap":false,"roots":[]}`
			body = strings.Replace(body, `"view":null`, `"view":`+view, 1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (s *watchServer) counts() (events, sessions int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eventCalls, s.sessionCalls
}

func seqOf(e string) int64 {
	var v struct {
		Seq int64 `json:"seq"`
	}
	_ = json.Unmarshal([]byte(e), &v)
	return v.Seq
}

// fixtureTime is the received_at of generated events: seq seconds past
// testTime.
func fixtureTime(seq int64) time.Time { return testTime.Add(time.Duration(seq) * time.Second) }

// harnessTime is the at of generated agent events.
func harnessTime(seq int64) time.Time {
	return testTime.Add(time.Duration(seq)*time.Second - 3*time.Millisecond)
}

// stored is m as the server stores and answers it: protojson with proto
// field names (sessionRun.record), under its seq, received_at and
// kind.
func stored(t *testing.T, seq int64, kind string, m *harnessv1.FromHarness) string {
	t.Helper()
	body, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	// The API answers the stored jsonb decoded into an any and encoded
	// again (ConversationAPI.Events), so do the same.
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	if body, err = json.Marshal(v); err != nil {
		t.Fatal(err)
	}
	return `{"seq":` + strconv.FormatInt(seq, 10) + `,"received_at":"` + fixtureTime(seq).Format(time.RFC3339Nano) +
		`","kind":"` + kind + `","event":` + string(body) + `}`
}

// agentEv is an AgentEvent of agent at per-agent seq agentSeq, its at
// the harnessTime of the stored seq.
func agentEv(agent string, agentSeq uint64, seq int64, set func(*harnessv1.AgentEvent)) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: agent, Seq: agentSeq, At: timestamppb.New(harnessTime(seq))}
	set(ev)
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

// storedAgent is a stored agent event of kind.
func storedAgent(t *testing.T, seq int64, kind, agent string, set func(*harnessv1.AgentEvent)) string {
	return stored(t, seq, kind, agentEv(agent, uint64(seq), seq, set))
}

func turnStarted(t *testing.T, seq int64, prompt string) string {
	return storedAgent(t, seq, "turn_started", "main", func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: &harnessv1.TurnStarted{TurnId: "turn-" + prompt, PromptId: prompt}}
	})
}

func turnCompleted(t *testing.T, seq int64, prompt string, ok bool) string {
	return storedAgent(t, seq, "turn_completed", "main", func(e *harnessv1.AgentEvent) {
		tc := &harnessv1.TurnCompleted{TurnId: "turn-" + prompt, PromptId: prompt, Success: ok}
		if !ok {
			tc.Error = "the model gave up"
			tc.Failure = harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES
		}
		e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: tc}
	})
}

func message(t *testing.T, seq int64, agent, text string) string {
	return storedAgent(t, seq, "message", agent, func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_Message{Message: &harnessv1.Message{Text: text}}
	})
}

func heartbeat(t *testing.T, seq int64) string {
	return stored(t, seq, "heartbeat", &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{
		Heartbeat: &harnessv1.Heartbeat{SentAt: timestamppb.New(harnessTime(seq))}}})
}

func agentStarted(t *testing.T, seq int64, agent, parent string) string {
	return storedAgent(t, seq, "agent_started", agent, func(e *harnessv1.AgentEvent) {
		e.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: &harnessv1.AgentStarted{
			ParentAgentId: parent, Name: agent, Model: "claude-opus-5-5", Provider: "anthropic"}}
	})
}
