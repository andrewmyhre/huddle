package server

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
)

// The egress allow-list over the real test Postgres (IMM-2464): the
// migration's table and checks, the duplicate refusal, the audit rows in
// the same transaction, the order a launch resolves in and the cascade.
// Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestProjectEgressOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "media-egress", Name: "media", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	targets := &fakeTargets{}
	a := NewProjectEgressAPI(pool, targets, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	pid := uuidString(project)
	add := func(kind, ns, svc string, port int32) error {
		in := &AddProjectEgressInput{ProjectID: pid}
		in.Body.Kind, in.Body.Namespace, in.Body.Service, in.Body.Port = kind, ns, svc, port
		_, err := a.Add(sctx, in)
		return err
	}
	for _, e := range []struct {
		kind, ns, svc string
		port          int32
	}{{"service", "media", "tv", 8989}, {"namespace", "media", "", 0}, {"service", "media", "movies", 0}, {"namespace", "aaa", "", 0}} {
		if err := add(e.kind, e.ns, e.svc, e.port); err != nil {
			t.Fatalf("add %+v: %v", e, err)
		}
	}
	if err := add("service", "media", "tv", 8989); err == nil {
		t.Error("a duplicate entry was stored")
	}
	list, err := a.List(ctx, &ProjectEgressInput{ProjectID: pid})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range list.Body.Entries {
		got = append(got, egress.Entry{Namespace: e.Namespace, Service: e.Service, Port: e.Port}.String())
	}
	want := []string{"namespace aaa", "namespace media", "service media/movies", "service media/tv:8989"}
	if len(got) != len(want) {
		t.Fatalf("list = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("list = %v, want %v", got, want)
		}
	}
	// A launch reads the same list in the same order.
	if _, _, err := a.LaunchServiceEgress(ctx, project); err != nil {
		t.Fatal(err)
	}
	if len(targets.resolved) != 1 || len(targets.resolved[0]) != 4 || targets.resolved[0][0].Namespace != "aaa" {
		t.Errorf("resolved %+v", targets.resolved)
	}

	// Delete one; another project's id for it is not found.
	other, _ := newUUID()
	if _, err := a.Delete(sctx, &ProjectEgressEntryInput{ProjectID: uuidString(other), EntryID: list.Body.Entries[0].ID}); err == nil {
		t.Error("deleting through another project succeeded")
	}
	if _, err := a.Delete(sctx, &ProjectEgressEntryInput{ProjectID: pid, EntryID: list.Body.Entries[0].ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Delete(sctx, &ProjectEgressEntryInput{ProjectID: pid, EntryID: list.Body.Entries[0].ID}); err == nil {
		t.Error("deleting a deleted entry succeeded")
	}
	rows, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "egress", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 || rows[0].Action != "disable" || rows[0].Subject != "namespace aaa" || rows[4].Subject != "service media/tv:8989" || rows[4].Actor != testSub {
		t.Errorf("audit rows = %+v", rows)
	}

	// The migration's own checks, beneath the API's.
	for name, sql := range map[string]string{
		"a namespace row with a service": "INSERT INTO project_egress (id, project_id, kind, namespace, service, created_by) VALUES (gen_random_uuid(), $1, 'namespace', 'media', 'x', 'x')",
		"a namespace row with a port":    "INSERT INTO project_egress (id, project_id, kind, namespace, port, created_by) VALUES (gen_random_uuid(), $1, 'namespace', 'media', 80, 'x')",
		"a service row with none":        "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'service', 'media', 'x')",
		"an unknown kind":                "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'host', 'media', 'x')",
		"an upper-case namespace":        "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'namespace', 'Media', 'x')",
		"a port too big":                 "INSERT INTO project_egress (id, project_id, kind, namespace, service, port, created_by) VALUES (gen_random_uuid(), $1, 'service', 'media', 's', 65536, 'x')",
		"a negative port":                "INSERT INTO project_egress (id, project_id, kind, namespace, service, port, created_by) VALUES (gen_random_uuid(), $1, 'service', 'media', 's', -1, 'x')",
		"a cluster row with a namespace": "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'cluster', 'media', 'x')",
		"a cluster row with a service":   "INSERT INTO project_egress (id, project_id, kind, namespace, service, created_by) VALUES (gen_random_uuid(), $1, 'cluster', '', 'x', 'x')",
		"a cluster row with a port":      "INSERT INTO project_egress (id, project_id, kind, namespace, port, created_by) VALUES (gen_random_uuid(), $1, 'cluster', '', 80, 'x')",
		"a namespace row with no name":   "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'namespace', '', 'x')",
		"no creator":                     "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'namespace', 'media2', '')",
	} {
		if _, err := pool.Exec(ctx, sql, project); err == nil {
			t.Errorf("the table took %s", name)
		}
	}
	if _, err := pool.Exec(ctx, "INSERT INTO project_egress (id, project_id, kind, namespace, service, port, created_by) VALUES (gen_random_uuid(), $1, 'service', 'media', 's', 65535, 'x')", project); err != nil {
		t.Errorf("the table refused a good row: %v", err)
	}

	// The whole-cluster row (IMM-2761): one per project, no namespace.
	for i, wantErr := range []bool{false, true} {
		_, err := pool.Exec(ctx, "INSERT INTO project_egress (id, project_id, kind, namespace, created_by) VALUES (gen_random_uuid(), $1, 'cluster', '', 'x')", project)
		if (err != nil) != wantErr {
			t.Errorf("cluster row insert %d: err = %v, want error %v", i, err, wantErr)
		}
	}

	// Custom CIDR rows (IMM-2762) through the API: stored canonically with
	// sorted ports, one row per distinct rule (the unique key holds the
	// cidr, protocol and ports), listed in the launch's order.
	a.WithCIDRFloor(testCIDRFloor(t))
	a.WithNodeIPs(func() ([]string, error) { return []string{"192.168.77.10"}, nil })
	addCIDR := func(cidr, proto string, ports ...int32) error {
		in := &AddProjectEgressInput{ProjectID: pid}
		in.Body.Kind, in.Body.CIDR, in.Body.Protocol, in.Body.Ports = "cidr", cidr, proto, ports
		_, err := a.Add(sctx, in)
		return err
	}
	for _, c := range []struct {
		cidr, proto string
		ports       []int32
	}{{"192.168.77.29", "tcp", []int32{8123, 80}}, {"192.168.77.29/32", "tcp", nil}, {"192.168.77.29/32", "udp", []int32{53}}, {"192.168.77.0/24", "", nil}, {"192.168.77.30/32", "tcp", []int32{80, 8123}}} {
		if err := addCIDR(c.cidr, c.proto, c.ports...); err != nil {
			t.Fatalf("add cidr %+v: %v", c, err)
		}
	}
	for _, c := range []struct {
		cidr, proto string
		ports       []int32
	}{{"192.168.77.29/32", "tcp", []int32{80, 8123}}, {"192.168.77.29/32", "tcp", nil}, {"192.168.77.10/32", "", nil}} {
		if err := addCIDR(c.cidr, c.proto, c.ports...); err == nil {
			t.Errorf("add cidr %+v succeeded, want a duplicate or floor refusal", c)
		}
	}
	// The whole-network row added above covers everything (IMM-3114): the
	// launch carries it alone. Without it, the CIDR rules are built.
	if rules, _, err := a.LaunchServiceEgress(ctx, project); err != nil || len(rules) != 1 || !rules[0].Cluster {
		t.Errorf("launch with the whole-network row = %+v, %v; want that one rule", rules, err)
	}
	if _, err := pool.Exec(ctx, "DELETE FROM project_egress WHERE project_id = $1 AND kind = 'cluster'", project); err != nil {
		t.Fatal(err)
	}
	rules, _, err := a.LaunchServiceEgress(ctx, project)
	if err != nil {
		t.Fatal(err)
	}
	var cidrs []string
	for _, r := range rules {
		if r.CIDR != "" {
			cidrs = append(cidrs, egress.CIDRText(r.CIDR, r.Protocol, r.Ports)+" except "+strings.Join(r.Except, ","))
		}
	}
	wantCIDRs := []string{
		"cidr 192.168.77.0/24 except 192.168.77.10/32,192.168.77.67/32,192.168.77.68/32",
		"cidr 192.168.77.29/32 tcp except ",
		"cidr 192.168.77.29/32 tcp 80,8123 except ",
		"cidr 192.168.77.29/32 udp 53 except ",
		"cidr 192.168.77.30/32 tcp 80,8123 except ",
	}
	if !slices.Equal(cidrs, wantCIDRs) {
		t.Errorf("cidr rules = %q, want %q", cidrs, wantCIDRs)
	}
	// Every statement names namespace (it has no default), so a refusal is the
	// cidr checks' and not a NOT NULL. The control row is the same shape and
	// must go in.
	const cols = "INSERT INTO project_egress (id, project_id, kind, namespace, service, port, cidr, protocol, ports, created_by) VALUES (gen_random_uuid(), $1, "
	if _, err := pool.Exec(ctx, cols+"'cidr', '', '', 0, '1.2.3.4/32', 'tcp', '{80,443}', 'x')", project); err != nil {
		t.Fatalf("the table refused a good cidr row: %v", err)
	}
	for name, sql := range map[string]string{
		"a cidr row with a namespace":  cols + "'cidr', 'media', '', 0, '1.2.3.5/32', '', '{}', 'x')",
		"a cidr row with a service":    cols + "'cidr', '', 's', 0, '1.2.3.5/32', '', '{}', 'x')",
		"a cidr row with a port":       cols + "'cidr', '', '', 80, '1.2.3.5/32', '', '{}', 'x')",
		"a cidr row with no cidr":      cols + "'cidr', '', '', 0, '', '', '{}', 'x')",
		"a cidr row with sctp":         cols + "'cidr', '', '', 0, '1.2.3.5/32', 'sctp', '{}', 'x')",
		"a cidr row with TCP in caps":  cols + "'cidr', '', '', 0, '1.2.3.5/32', 'TCP', '{}', 'x')",
		"ports with no protocol":       cols + "'cidr', '', '', 0, '1.2.3.5/32', '', '{80}', 'x')",
		"seventeen ports":              cols + "'cidr', '', '', 0, '1.2.3.5/32', 'tcp', '{1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17}', 'x')",
		"a namespace row with a cidr":  cols + "'namespace', 'media3', '', 0, '1.2.3.5/32', '', '{}', 'x')",
		"a namespace row with a proto": cols + "'namespace', 'media3', '', 0, '', 'tcp', '{}', 'x')",
		"a namespace row with ports":   cols + "'namespace', 'media3', '', 0, '', '', '{80}', 'x')",
		"a cluster row with ports":     cols + "'cluster', '', '', 0, '', '', '{80}', 'x')",
		"a service row with a cidr":    cols + "'service', 'media3', 's', 0, '1.2.3.5/32', '', '{}', 'x')",
		"the same cidr row twice":      cols + "'cidr', '', '', 0, '1.2.3.4/32', 'tcp', '{80,443}', 'x')",
	} {
		if _, err := pool.Exec(ctx, sql, project); err == nil {
			t.Errorf("the table took %s", name)
		}
	}
	// Rows that differ in one column of the unique key are different rows, so a
	// key missing a column would refuse one of them.
	for name, sql := range map[string]string{
		"another cidr":    cols + "'cidr', '', '', 0, '1.2.3.6/32', 'tcp', '{80,443}', 'x')",
		"another proto":   cols + "'cidr', '', '', 0, '1.2.3.4/32', 'udp', '{80,443}', 'x')",
		"other ports":     cols + "'cidr', '', '', 0, '1.2.3.4/32', 'tcp', '{80}', 'x')",
		"sixteen ports":   cols + "'cidr', '', '', 0, '1.2.3.4/32', 'tcp', '{1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16}', 'x')",
		"no ports at all": cols + "'cidr', '', '', 0, '1.2.3.4/32', '', '{}', 'x')",
	} {
		if _, err := pool.Exec(ctx, sql, project); err != nil {
			t.Errorf("the table refused %s: %v", name, err)
		}
	}

	// The rows go with the project.
	if _, err := q.DeleteProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"project_egress", "project_audit_events"} {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM "+table+" WHERE project_id = $1", project).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s keeps %d rows of a deleted project", table, n)
		}
	}
	if err := add("namespace", "media", "", 0); err == nil {
		t.Error("add in a deleted project succeeded")
	}
}
