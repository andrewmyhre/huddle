package server

import (
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// TestWarnGlobalBindings: each stored global binding of a role other than
// Admin is logged once, with its subject and role; the Admin's own binding
// and bindings in an organization or a project are not (IMM-2254).
func TestWarnGlobalBindings(t *testing.T) {
	t.Parallel()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	for _, g := range [][3]string{
		{"root", db.AdminRole, db.Global},
		{"stray-a", "Manager", db.Global},
		{"stray-b", "Contributor", db.Global},
		{"member", "Contributor", "p1"},
		{"owner", db.OrganizationOwnerRole, "org:a0000000-0000-4000-8000-0000000000a0"},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	core, logs := observer.New(zapcore.WarnLevel)
	WarnGlobalBindings(e, zap.New(core))
	got := map[string]string{}
	for _, entry := range logs.All() {
		fields := entry.ContextMap()
		got[fields["subject"].(string)] = fields["role"].(string)
	}
	if len(got) != 2 || got["stray-a"] != "Manager" || got["stray-b"] != "Contributor" || logs.Len() != 2 {
		t.Errorf("logged %v (%d entries), want stray-a/Manager and stray-b/Contributor only", got, logs.Len())
	}

	clean, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := clean.AddGroupingPolicy("root", db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	core, logs = observer.New(zapcore.WarnLevel)
	WarnGlobalBindings(clean, zap.New(core))
	if logs.Len() != 0 {
		t.Errorf("a clean policy logged %d entries", logs.Len())
	}
}
