package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/client"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// TestClientSendStructuredRoundTrip: over the real router, the Go client's
// SendStructured[T] sends T's schema, which the server accepts and the
// harness is sent, and StructuredResponse[T].WaitForReply returns the
// turn's value as a T, for a new session and a follow-up; a turn whose
// value does not fit T is a *StructuredDecodeError holding it, and a
// failed turn is the *TurnFailedError (IMM-2215).
func TestClientSendStructuredRoundTrip(t *testing.T) {
	t.Parallel()
	plan := &sessionPlan{}
	rig := newConvAPIRig(t, plan)
	rig.launcher.caps = &harnessv1.Capabilities{StructuredOutput: true}
	rig.launcher.onPrompt = structuredAnswer(plan, func(promptID string) *harnessv1.TurnCompleted {
		switch {
		case strings.HasSuffix(promptID, "-2"):
			return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"risks":"none","summary":"x"}`)}
		case strings.HasSuffix(promptID, "-3"):
			return &harnessv1.TurnCompleted{Error: "gave up after 3 attempts", Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES}
		}
		return &harnessv1.TurnCompleted{Success: true, StructuredOutput: structuredValue(t, `{"risks":[{"title":"deadline","severity":3}],"summary":"one risk"}`)}
	})
	srv := httptest.NewServer(rig.h)
	defer srv.Close()
	c := client.New(srv.URL, srv.Client(), client.WithHeader("Cookie", SessionCookie+"="+testSessionID))
	ctx := context.Background()

	req, err := client.NewMessage().WithMessage("list the risks").
		WithProvider(&client.Provider{ID: rig.provider, Model: "claude-test"}).Build()
	if err != nil {
		t.Fatal(err)
	}
	sent, err := client.SendStructured[roundTrip](ctx, c, rig.project, req)
	if err != nil {
		t.Fatal(err)
	}
	got, m, err := sent.WaitForReply(ctx)
	if err != nil || got.Summary != "one risk" || len(got.Risks) != 1 || got.Risks[0].Title != "deadline" || got.Risks[0].Severity != 3 || m == nil {
		t.Fatalf("WaitForReply = %+v, %+v, %v", got, m, err)
	}
	sess := rig.launcher.all()[0]
	sess.mu.Lock()
	schemas := sess.schemas
	sess.mu.Unlock()
	if len(schemas) != 1 || schemas[0] == nil {
		t.Fatalf("schemas sent to the harness = %v, want one", schemas)
	}

	follow, err := client.NewMessage().ForSession(sent.SessionID).WithMessage("again").Build()
	if err != nil {
		t.Fatal(err)
	}
	next, err := client.SendStructured[roundTrip](ctx, c, rig.project, follow)
	if err != nil {
		t.Fatal(err)
	}
	_, m, err = next.WaitForReply(ctx)
	var de *client.StructuredDecodeError
	if !errors.As(err, &de) || !strings.Contains(string(de.Raw), `"risks":"none"`) || m == nil {
		t.Errorf("a value that does not fit: %v, want a *StructuredDecodeError with the raw value", err)
	}

	third, err := client.SendStructured[roundTrip](ctx, c, rig.project, client.SendMessageRequest{SessionID: sent.SessionID, Message: "once more"})
	if err != nil {
		t.Fatal(err)
	}
	_, m, err = third.WaitForReply(ctx)
	var tf *client.TurnFailedError
	if !errors.As(err, &tf) || tf.Failure != client.FailureStructuredOutputRetries || m == nil {
		t.Errorf("a failed turn: %v, want a *TurnFailedError with the message", err)
	}
}
