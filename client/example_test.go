package client_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"time"

	"github.com/andrewmyhre/huddle/client"
)

// A signed-in user who can reach more than one organization names the one
// its project slugs are resolved in. A project token does not need this,
// and must not send another organization: the header is applied first, so
// the token's call would become a 403. client/docs/getting-started.md
// shows this example.
func ExampleWithOrganization() {
	base := "https://huddle-go.example.com"
	jar, err := cookiejar.New(nil)
	if err != nil {
		fmt.Println(err)
		return
	}
	u, err := url.Parse(base)
	if err != nil {
		fmt.Println(err)
		return
	}
	jar.SetCookies(u, []*http.Cookie{{Name: "huddle_session", Value: os.Getenv("HUDDLE_SESSION")}})
	c := client.New(base, &http.Client{Jar: jar, Timeout: time.Minute},
		client.WithOrganization("acme"))
	providers, err := c.ListProjectProviders(context.Background(), "web") // acme's web
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(providers.Providers))
}

// Risks is the reply ExampleSchemaFor asks for.
type Risks struct {
	Risks []struct {
		Title    string `json:"title" description:"One line."`
		Severity int    `json:"severity" description:"1 (low) to 5 (high)."`
	} `json:"risks"`
}

// Send a message whose reply is a typed value: SendStructured asks for
// Risks's schema, and the response's WaitForReply decodes the turn's
// value into a Risks. client/docs/structured-output.md shows this example.
func ExampleSendStructured() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
		client.WithToken(os.Getenv("HUDDLE_TOKEN")))
	project := "acme-app"

	req, err := client.NewMessage().WithMessage("List the top risks in the plan.").Build()
	if err != nil {
		fmt.Println(err)
		return
	}
	sent, err := client.SendStructured[Risks](ctx, c, project, req)
	if err != nil {
		fmt.Println(err)
		return
	}
	risks, m, err := sent.WaitForReply(ctx)
	var failed *client.TurnFailedError
	var bad *client.StructuredDecodeError
	switch {
	case errors.As(err, &failed):
		fmt.Println("no structured reply:", failed.Failure, failed.Reason)
		return
	case errors.As(err, &bad):
		fmt.Println("the reply does not fit Risks:", string(bad.Raw))
		return
	case err != nil:
		fmt.Println(err) // a *SessionEndedError, ctx's or an API error
		return
	}
	fmt.Println(len(risks.Risks), "risks; the text with them:", m.Reply)

	// A follow-up in the same session, typed the same way.
	follow, err := client.NewMessage().ForSession(sent.SessionID).WithMessage("Which first?").Build()
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := client.SendStructured[Risks](ctx, c, project, follow); err != nil {
		fmt.Println(err)
	}
}

// Ask for a structured reply in a new session: SchemaFor derives the JSON
// Schema from a Go type, SendMessage carries it with the message,
// WaitForReply waits for the turn, and DecodeStructured decodes its value.
// client/docs/structured-output.md shows this example.
func ExampleSchemaFor() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
		client.WithToken(os.Getenv("HUDDLE_TOKEN")))
	project := "acme-app"

	schema, err := client.SchemaFor[Risks]()
	if err != nil {
		fmt.Println(err)
		return
	}
	sent, err := c.SendMessage(ctx, project, client.SendMessageRequest{
		// No SessionID: a new session, on the project's default provider
		// and model. Set SessionID to send to an existing one.
		Message:      "List the top risks in the plan.",
		OutputSchema: schema, // nil: an unstructured reply
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	m, err := c.WaitForReply(ctx, project, sent.SessionID, sent.PromptID)
	var failed *client.TurnFailedError
	var ended *client.SessionEndedError
	switch {
	case errors.As(err, &failed):
		fmt.Println("no structured reply:", failed.Failure, failed.Reason)
		return
	case errors.As(err, &ended):
		fmt.Println("the session ended first:", ended.Status)
		return
	case err != nil:
		fmt.Println(err) // ctx's deadline, or an API error
		return
	}
	risks, err := client.DecodeStructured[Risks](m)
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, r := range risks.Risks {
		fmt.Println(r.Severity, r.Title)
	}
}

// Build a request with NewMessage: a new session asking for a structured
// reply, WaitForReply for its turn, then a follow-up in the same session.
// Build checks the request first, so a conflicting or malformed one never
// reaches the server. client/docs/sending-messages.md shows this example.
func ExampleNewMessage() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
		client.WithToken(os.Getenv("HUDDLE_TOKEN")))
	project := "acme-app"

	req, err := client.NewMessage().
		WithMessage("List the top risks in the plan.").
		WithOutputType(Risks{}). // the reply is a Risks
		WithTitle("Plan risks"). // a new session: no ForSession
		Build()
	if err != nil {
		fmt.Println(err)
		return
	}
	sent, err := c.SendMessage(ctx, project, req)
	if err != nil {
		fmt.Println(err)
		return
	}
	m, err := c.WaitForReply(ctx, project, sent.SessionID, sent.PromptID)
	if err != nil {
		fmt.Println(err) // a *TurnFailedError, a *SessionEndedError or ctx's
		return
	}
	risks, err := client.DecodeStructured[Risks](m)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(len(risks.Risks), "risks")

	// A follow-up in the same session, unstructured.
	req, err = client.NewMessage().
		ForSession(sent.SessionID).
		WithMessage("Which one should we fix first?").
		Build()
	if err != nil {
		fmt.Println(err)
		return
	}
	next, err := c.SendMessage(ctx, project, req)
	if err != nil {
		fmt.Println(err)
		return
	}
	if _, err := c.WaitForReply(ctx, project, next.SessionID, next.PromptID); err != nil {
		fmt.Println(err)
		return
	}
	// The reply's text is its message's Reply; every event of the turn is on
	// the session's events (see ExampleSendMessageResponse_Watch).
}

// Send a message and watch its turn: each event kind has its own handler,
// unset ones are skipped, and Watch returns once the turn has completed.
// client/docs/waiting-and-watching.md leads with this example.
func ExampleSendMessageResponse_Watch() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
		client.WithToken(os.Getenv("HUDDLE_TOKEN")))

	req, err := client.NewMessage().WithMessage("List the top risks in the plan.").WithOutputType(Risks{}).Build()
	if err != nil {
		fmt.Println(err)
		return
	}
	sent, err := c.SendMessage(ctx, "acme-app", req)
	if err != nil {
		fmt.Println(err)
		return
	}
	err = sent.Watch(ctx, client.Handlers{
		AgentStarted: func(e client.AgentStarted) error {
			fmt.Println("agent", e.AgentID, "on", e.Model, "parent", e.ParentAgentID)
			return nil
		},
		ToolStarted: func(e client.ToolStarted) error {
			fmt.Println("tool", e.Name, e.InputSummary)
			return nil
		},
		Message: func(e client.Message) error {
			if e.ParentAgentID == "" { // the root agent, the one that answers you
				fmt.Println(e.Text)
			}
			return nil
		},
		TurnCompleted: func(e client.TurnCompleted) error {
			if e.PromptID != sent.PromptID {
				return nil
			}
			risks, err := client.DecodeTurnStructured[Risks](e)
			if err != nil {
				return nil // Watch returns the *TurnFailedError itself
			}
			fmt.Println(len(risks.Risks), "risks")
			return nil
		},
	})
	if err != nil {
		fmt.Println(err) // a *TurnFailedError, a *SessionEndedError, ctx's, or an API error
	}
}

// Follow a whole session from where an earlier watch stopped, until it is
// stopped, fails or is interrupted. Any sees every event.
func ExampleClient_Watch() {
	ctx := context.Background()
	c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
		client.WithToken(os.Getenv("HUDDLE_TOKEN")))
	var last int64 = 42 // the last Seq handled before
	err := c.Watch(ctx, "acme-app", os.Getenv("SESSION_ID"), client.Handlers{
		TurnStarted: func(e client.TurnStarted) error {
			fmt.Println("turn", e.TurnID, "for", e.PromptID)
			return nil
		},
		PermissionRequested: func(e client.PermissionRequested) error {
			fmt.Println("waiting on a person:", e.ToolName)
			return nil
		},
		Any: func(e client.Event) error {
			last = e.Seq // resume with client.AfterSeq(last)
			return nil
		},
	}, client.AfterSeq(last))
	if err != nil {
		fmt.Println(err)
	}
}

// Watch a message's turn without blocking, and stop it if the user gives
// up first.
func ExampleSendMessageResponse_WatchAsync() {
	ctx := context.Background()
	c := client.New("https://huddle-go.example.com", &http.Client{Timeout: time.Minute},
		client.WithToken(os.Getenv("HUDDLE_TOKEN")))
	sent, err := c.SendMessage(ctx, "acme-app", client.SendMessageRequest{Message: "Summarise the plan."})
	if err != nil {
		fmt.Println(err)
		return
	}
	userCancelled := make(chan struct{})
	w := sent.WatchAsync(ctx, client.Handlers{
		Message: func(e client.Message) error { fmt.Println(e.Text); return nil },
	})
	select {
	case <-w.Done():
		if err := w.Err(); err != nil {
			fmt.Println(err) // what sent.Watch would have returned
		}
	case <-userCancelled:
		w.Stop() // returns at once
		fmt.Println(errors.Is(w.Wait(), client.ErrWatchStopped))
	}
}
