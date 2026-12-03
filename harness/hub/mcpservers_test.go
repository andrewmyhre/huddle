// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package hub

import (
	"context"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

func mcpHello(capable bool) *harnessv1.FromHarness {
	m := helloMsg()
	m.GetHello().Capabilities.LiveMcpServers = capable
	return m
}

func mcpEntry(name string, tier harnessv1.McpTier) *harnessv1.McpServer {
	return &harnessv1.McpServer{Name: name, Tier: tier}
}

// A list set before a harness attaches reaches it right after Attached, a
// later one replaces it on the live stream, and an empty one clears it
// (IMM-2773).
func TestMcpServersSentAfterAttachedAndOnChange(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetMcpServers(context.Background(), []*harnessv1.McpServer{
		mcpEntry("monarch", harnessv1.McpTier_MCP_TIER_PROJECT), mcpEntry("docs", harnessv1.McpTier_MCP_TIER_INSTALL),
	}); err != nil {
		t.Fatalf("SetMcpServers before attach: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, mcpHello(true))
	recvAttached(t, s, map[string]uint64{})
	// A sentinel sent now must arrive after the list, so a list that was
	// never sent fails on the order, not on a receive timeout.
	if err := sess.InterruptTurn(context.Background(), "t-first"); err != nil {
		t.Fatal(err)
	}
	first := recvTo(t, s, 2*time.Second)
	got := first.GetMcpServers()
	if got == nil || len(got.GetServers()) != 2 || got.GetServers()[0].GetName() != "monarch" || got.GetServers()[0].GetTier() != harnessv1.McpTier_MCP_TIER_PROJECT {
		t.Fatalf("first message after Attached = %v, want monarch (project) and docs", first)
	}
	if m := recvTo(t, s, 2*time.Second); m.GetInterruptTurn() == nil {
		t.Fatalf("second message = %v, want the sentinel", m)
	}
	if !sess.LiveMcpServersSupported() {
		t.Fatal("LiveMcpServersSupported = false after a capable Hello")
	}
	if err := sess.SetMcpServers(context.Background(), []*harnessv1.McpServer{mcpEntry("docs", harnessv1.McpTier_MCP_TIER_INSTALL)}); err != nil {
		t.Fatalf("SetMcpServers mid-session: %v", err)
	}
	got = recvTo(t, s, 2*time.Second).GetMcpServers()
	if got == nil || len(got.GetServers()) != 1 || got.GetServers()[0].GetName() != "docs" {
		t.Fatalf("servers after removal = %v, want only docs", got)
	}
	if err := sess.SetMcpServers(context.Background(), nil); err != nil {
		t.Fatalf("clear: %v", err)
	}
	got = recvTo(t, s, 2*time.Second).GetMcpServers()
	if got == nil || len(got.GetServers()) != 0 {
		t.Fatalf("servers after clear = %v, want an empty list", got)
	}
}

// A harness without live_mcp_servers is sent nothing, before or after
// Attached, and the hub says it is unsupported.
func TestMcpServersNotSentWithoutCapability(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetMcpServers(context.Background(), []*harnessv1.McpServer{mcpEntry("docs", harnessv1.McpTier_MCP_TIER_INSTALL)}); err != nil {
		t.Fatalf("SetMcpServers: %v", err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, mcpHello(false))
	recvAttached(t, s, map[string]uint64{})
	if err := sess.SetMcpServers(context.Background(), nil); err != nil {
		t.Fatalf("SetMcpServers: %v", err)
	}
	if sess.LiveMcpServersSupported() {
		t.Fatal("LiveMcpServersSupported = true for a harness that did not say so")
	}
	if err := sess.InterruptTurn(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	if got := recvTo(t, s, 2*time.Second); got.GetMcpServers() != nil || got.GetInterruptTurn() == nil {
		t.Fatalf("next message = %v, want only the InterruptTurn", got)
	}
}

// A list set on an ended session is refused.
func TestMcpServersRefusedAfterEnd(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	sess.mu.Lock()
	sess.ended = true
	sess.mu.Unlock()
	if err := sess.SetMcpServers(context.Background(), nil); err != ErrNotConnected {
		t.Fatalf("SetMcpServers after end = %v, want ErrNotConnected", err)
	}
}

// With the list set before the harness attaches, the message right after
// Attached is the McpServers list, not a timeout: a sentinel sent first
// arrives second (IMM-2773).
func TestMcpServersIsTheMessageAfterAttached(t *testing.T) {
	th := startHub(t)
	sess, err := th.hub.Launch(context.Background(), Spec{})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	if err := sess.SetMcpServers(context.Background(), []*harnessv1.McpServer{mcpEntry("monarch", harnessv1.McpTier_MCP_TIER_PROJECT)}); err != nil {
		t.Fatal(err)
	}
	s := th.attach(t, sess.ID(), th.driver.dial(sess.ID()).Token)
	send(t, s, mcpHello(true))
	recvAttached(t, s, map[string]uint64{})
	if err := sess.InterruptTurn(context.Background(), "sentinel"); err != nil {
		t.Fatal(err)
	}
	first := recvTo(t, s, 2*time.Second)
	if got := first.GetMcpServers(); got == nil || len(got.GetServers()) != 1 || got.GetServers()[0].GetName() != "monarch" {
		t.Fatalf("first message after Attached = %v, want McpServers [monarch]", first)
	}
	if second := recvTo(t, s, 2*time.Second); second.GetInterruptTurn() == nil {
		t.Fatalf("second message = %v, want the InterruptTurn sentinel", second)
	}
}
