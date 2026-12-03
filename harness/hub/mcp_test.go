// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"errors"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// RespondMCPListTools and RespondMCPCallTool (IMM-2675) reach the harness
// whole, are refused before a stream is attached or without a request id,
// and the harness's McpListTools, McpCallTool and McpCancel reach Events
// without touching the tree.
func TestRespondMCP(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	list := &harnessv1.McpListToolsResult{RequestId: "m1", ToolsJson: `[{"name":"a"}]`}
	call := &harnessv1.McpCallToolResult{RequestId: "m2", ContentJson: `[]`, IsError: true}
	if err := sess.RespondMCPListTools(context.Background(), list); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("list before attach = %v", err)
	}
	if err := sess.RespondMCPCallTool(context.Background(), call); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("call before attach = %v", err)
	}
	if err := sess.RespondMCPListTools(context.Background(), &harnessv1.McpListToolsResult{}); !errors.Is(err, ErrInvalidMCP) {
		t.Fatalf("list with no id = %v", err)
	}
	if err := sess.RespondMCPCallTool(context.Background(), &harnessv1.McpCallToolResult{}); !errors.Is(err, ErrInvalidMCP) {
		t.Fatalf("call with no id = %v", err)
	}
	token := th.driver.dial(sess.ID()).Token
	s := th.attach(t, sess.ID(), token)
	send(t, s, helloMsg())
	waitFor(t, "hello applied", func() bool { return sess.View().Helloed })
	recvAttached(t, s, map[string]uint64{})

	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpListTools{McpListTools: &harnessv1.McpListTools{RequestId: "m1", Server: "x"}}})
	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCallTool{McpCallTool: &harnessv1.McpCallTool{RequestId: "m2", Server: "x", Tool: "t", ArgumentsJson: `{"a":1}`}}})
	send(t, s, &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCancel{McpCancel: &harnessv1.McpCancel{RequestId: "m2"}}})
	<-sess.Events() // the Hello
	for i, check := range []func(*harnessv1.FromHarness) bool{
		func(m *harnessv1.FromHarness) bool { return m.GetMcpListTools().GetRequestId() == "m1" },
		func(m *harnessv1.FromHarness) bool {
			c := m.GetMcpCallTool()
			return c.GetRequestId() == "m2" && c.GetTool() == "t" && c.GetArgumentsJson() == `{"a":1}`
		},
		func(m *harnessv1.FromHarness) bool { return m.GetMcpCancel().GetRequestId() == "m2" },
	} {
		select {
		case m := <-sess.Events():
			if !check(m) {
				t.Fatalf("event %d = %v", i, m)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("event %d did not reach Events", i)
		}
	}

	if err := sess.RespondMCPListTools(context.Background(), list); err != nil {
		t.Fatal(err)
	}
	if r := recvTo(t, s, 2*time.Second).GetMcpListToolsResult(); r.GetRequestId() != "m1" || r.GetToolsJson() != list.ToolsJson {
		t.Fatalf("list result = %v", r)
	}
	if err := sess.RespondMCPCallTool(context.Background(), call); err != nil {
		t.Fatal(err)
	}
	if r := recvTo(t, s, 2*time.Second).GetMcpCallToolResult(); r.GetRequestId() != "m2" || !r.GetIsError() {
		t.Fatalf("call result = %v", r)
	}
}
