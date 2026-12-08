package server

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/egress"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// Custom CIDR entries (IMM-2762) through the allow-list API, over the same
// in-memory store as projectegress_test.go.

// testCIDRFloor is the cluster half of the deployed floor (charts/huddle, values-dev.yaml and templates/api.yaml).
func testCIDRFloor(t *testing.T) egress.CIDRFloor {
	t.Helper()
	f, err := egress.NewCIDRFloor([]string{"10.0.0.0/8", "10.96.0.0/12", "172.16.0.0/12", "192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func cidrBody(t *testing.T, m map[string]any) string {
	t.Helper()
	m["kind"] = "cidr"
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func (rig *egressRig) addCIDR(t *testing.T, m map[string]any) (int, string) {
	t.Helper()
	rec := rig.do(t, http.MethodPost, egressPath(rig.project), cidrBody(t, m))
	return rec.Code, rec.Body.String()
}

// TestProjectEgressCIDRAddListDelete: a cidr entry is stored canonically
// with its protocol and sorted ports, without asking discovery (which may be
// off), listed with them, and audited under its words.
func TestProjectEgressCIDRAddListDelete(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.api.WithCIDRFloor(testCIDRFloor(t))
	rig.targets.err = errEgressDiscoveryOff // custom CIDRs need no discovery
	if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.77.29", "protocol": "tcp", "ports": []int{8123, 80, 8123}}); code != http.StatusCreated {
		t.Fatalf("add = %d: %s", code, body)
	}
	if n := rig.targets.checks(); n != 0 {
		t.Errorf("a cidr entry asked discovery %d times, want 0", n)
	}
	entries := rig.list(t)
	if len(entries) != 1 {
		t.Fatalf("entries = %+v", entries)
	}
	e := entries[0]
	if e.Kind != "cidr" || e.CIDR != "192.168.77.29/32" || e.Protocol != "tcp" || !reflect.DeepEqual(e.Ports, []int32{80, 8123}) || e.Namespace != "" {
		t.Errorf("entry = %+v, want cidr 192.168.77.29/32 tcp [80 8123]", e)
	}
	if got, want := rig.auditLines(), []string{"egress enable cidr 192.168.77.29/32 tcp 80,8123 " + testSub}; !reflect.DeepEqual(got, want) {
		t.Errorf("audit = %v, want %v", got, want)
	}
	// The same entry again, spelled differently, is a duplicate.
	if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.77.29/32", "protocol": "tcp", "ports": []int{8123, 80}}); code != http.StatusConflict || !strings.Contains(body, "already") {
		t.Errorf("duplicate = %d: %s", code, body)
	}
	// Another port list is another entry.
	if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.77.29/32", "protocol": "tcp"}); code != http.StatusCreated {
		t.Errorf("all ports = %d: %s", code, body)
	}
	if rec := rig.do(t, http.MethodDelete, egressEntryPath(rig.project, e.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	last := rig.auditLines()[len(rig.auditLines())-1]
	if last != "egress disable cidr 192.168.77.29/32 tcp 80,8123 "+testSub {
		t.Errorf("delete audit = %q", last)
	}
}

// TestProjectEgressCIDRRefusals: the floor is a 422 with the code floor;
// other malformed input is a 422; no floor configured is a 503; each stores
// nothing.
func TestProjectEgressCIDRRefusals(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.api.WithCIDRFloor(testCIDRFloor(t))
	for name, c := range map[string]struct {
		body map[string]any
		code int
		text string
	}{
		"a node":              {map[string]any{"cidr": "192.168.77.10/32"}, 422, "inside 192.168.77.10/32"},
		"the pod pool":        {map[string]any{"cidr": "10.4.0.0/16", "protocol": "tcp", "ports": []int{80}}, 422, "inside 10.0.0.0/8"},
		"the service range":   {map[string]any{"cidr": "10.96.0.1"}, 422, "inside 10.0.0.0/8"},
		"loopback":            {map[string]any{"cidr": "127.0.0.1/32"}, 422, "127.0.0.0/8"},
		"metadata":            {map[string]any{"cidr": "169.254.169.254/32"}, 422, "169.254.0.0/16"},
		"not a cidr":          {map[string]any{"cidr": "home assistant"}, 422, "not a CIDR"},
		"host bits":           {map[string]any{"cidr": "192.168.77.29/24"}, 422, "host bits"},
		"mapped v6":           {map[string]any{"cidr": "::ffff:192.168.77.10/128"}, 422, "IPv4-mapped"},
		"v6 world":            {map[string]any{"cidr": "::/0"}, 422, "/32 or narrower"},
		"v6 ula":              {map[string]any{"cidr": "fd00::/48"}, 422, "global unicast"},
		"ports without proto": {map[string]any{"cidr": "192.168.77.29/32", "ports": []int{80}}, 422, "need a protocol"},
		"port 0":              {map[string]any{"cidr": "192.168.77.29/32", "protocol": "tcp", "ports": []int{0}}, 422, "port 0"},
		"port 70000":          {map[string]any{"cidr": "192.168.77.29/32", "protocol": "udp", "ports": []int{70000}}, 422, ""},
		"a namespace":         {map[string]any{"cidr": "192.168.77.29/32", "namespace": "media"}, 422, "names no namespace"},
		"no cidr":             {map[string]any{}, 422, "not a CIDR"},
		"sctp":                {map[string]any{"cidr": "192.168.77.29/32", "protocol": "sctp"}, 422, ""},
	} {
		if code, body := rig.addCIDR(t, c.body); code != c.code || !strings.Contains(body, c.text) {
			t.Errorf("%s: add = %d: %s, want %d containing %q", name, code, body, c.code, c.text)
		}
	}
	if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.77.10/32"}); code != 422 || !strings.Contains(body, `"floor"`) {
		t.Errorf("a floor refusal must carry the code floor: %d %s", code, body)
	}
	// The other kinds name no cidr, protocol or ports.
	for name, body := range map[string]string{
		"namespace + cidr": `{"kind":"namespace","namespace":"media","cidr":"192.168.77.29/32"}`,
		"service + ports":  `{"kind":"service","namespace":"media","service":"tv","ports":[80]}`,
		"cluster + proto":  `{"kind":"cluster","protocol":"tcp"}`,
	} {
		if rec := rig.do(t, http.MethodPost, egressPath(rig.project), body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d: %s", name, rec.Code, rec.Body)
		}
	}
	if rig.rowCount() != 0 || len(rig.auditLines()) != 0 {
		t.Errorf("refusals stored %d rows, %d audit lines", rig.rowCount(), len(rig.auditLines()))
	}
	// No cluster ranges configured: custom CIDRs are off.
	off := newEgressRig(t)
	if code, body := off.addCIDR(t, map[string]any{"cidr": "192.168.77.29/32"}); code != http.StatusServiceUnavailable || !strings.Contains(body, "EGRESS_FLOOR_CIDRS") {
		t.Errorf("no floor: add = %d: %s", code, body)
	}
	// A /24 holding the nodes is accepted: it is built without them.
	if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.77.0/24", "protocol": "tcp", "ports": []int{443}}); code != http.StatusCreated {
		t.Errorf("the LAN /24 = %d: %s", code, body)
	}
}

// TestProjectEgressCIDRCountsAgainstTheEntryLimit: a cidr entry is one of
// the 64.
func TestProjectEgressCIDRCountsAgainstTheEntryLimit(t *testing.T) {
	t.Parallel()
	rig := newEgressRig(t)
	rig.api.WithCIDRFloor(testCIDRFloor(t))
	for i := range maxProjectEgress {
		if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.78." + istr(i) + "/32"}); code != http.StatusCreated {
			t.Fatalf("entry %d = %d: %s", i, code, body)
		}
	}
	if code, body := rig.addCIDR(t, map[string]any{"cidr": "192.168.2.1/32"}); code != http.StatusUnprocessableEntity || !strings.Contains(body, "64") {
		t.Errorf("the 65th = %d: %s", code, body)
	}
}

func istr(i int) string { b, _ := json.Marshal(i); return string(b) }

// cidrLaunchRig is launchRig with cidr rows added.
func cidrLaunchRig(t *testing.T, rows ...sqlc.ProjectEgress) (*ProjectEgressAPI, *fakeTargets, pgtype.UUID) {
	t.Helper()
	a, store, targets, project := launchRig(t)
	a.WithCIDRFloor(testCIDRFloor(t))
	a.WithNodeIPs(func() ([]string, error) { return []string{"192.168.77.10", "192.168.77.67", "192.168.77.68"}, nil })
	for _, r := range rows {
		id, _ := newUUID()
		r.ID, r.ProjectID, r.Kind, r.CreatedBy = id, project, egressKindCIDR, testSub
		store.rows = append(store.rows, r)
	}
	return a, targets, project
}

// TestLaunchServiceEgressCIDR: cidr rows become rules built with the floor
// as it is now, before the discovery rules, and survive discovery being
// off; discovery is not asked for them.
func TestLaunchServiceEgressCIDR(t *testing.T) {
	t.Parallel()
	a, targets, project := cidrLaunchRig(t,
		sqlc.ProjectEgress{Cidr: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{8123}},
		sqlc.ProjectEgress{Cidr: "192.168.77.0/24", Protocol: "", Ports: []int32{}},
	)
	targets.set(egress.Resolution{}, errEgressDiscoveryOff)
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	want := []runtime.ServiceEndpoint{
		{CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{8123}},
		{CIDR: "192.168.77.0/24", Except: []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}, Ports: []int32{}},
	}
	if !reflect.DeepEqual(rules, want) {
		t.Errorf("rules = %+v\nwant   %+v", rules, want)
	}
	if len(notices) != 0 || len(targets.resolved) != 0 {
		t.Errorf("notices %+v, resolved %d; custom CIDRs alone need no discovery", notices, len(targets.resolved))
	}
}

// TestLaunchServiceEgressCIDRFloorGrew: a row that the floor now refuses (a
// node added to the floor after the row was stored) gives no rule and a
// notice, and does not stop the rest of the list.
func TestLaunchServiceEgressCIDRFloorGrew(t *testing.T) {
	t.Parallel()
	a, targets, project := cidrLaunchRig(t,
		sqlc.ProjectEgress{Cidr: "192.168.77.67/32", Protocol: "tcp", Ports: []int32{22}},
		sqlc.ProjectEgress{Cidr: "192.168.77.29/32", Ports: []int32{}},
	)
	targets.set(egress.Resolution{}, nil)
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != 1 || rules[0].CIDR != "192.168.77.29/32" {
		t.Errorf("rules = %+v, want only the safe one", rules)
	}
	if len(notices) != 1 || notices[0].Code != NoticeEgressSkipped || !strings.Contains(notices[0].Text, "cidr 192.168.77.67/32 tcp 22") {
		t.Errorf("notices = %+v", notices)
	}
	// No floor at all (the setting removed): nothing is built, with a notice.
	a.WithCIDRFloor(egress.CIDRFloor{})
	rules, notices, err = a.LaunchServiceEgress(context.Background(), project)
	if err != nil || len(rules) != 0 || len(notices) != 1 || !strings.Contains(notices[0].Text, "2 custom CIDR") {
		t.Errorf("no floor: %+v, %+v, %v", rules, notices, err)
	}
}

// TestLaunchServiceEgressCIDRAndTheCap: the CIDR rules come first and count
// against the cap of 64, so the discovery rules give way and are named.
func TestLaunchServiceEgressCIDRAndTheCap(t *testing.T) {
	t.Parallel()
	rows := make([]sqlc.ProjectEgress, 0, 3)
	for _, c := range []string{"192.168.78.1/32", "192.168.78.2/32", "192.168.78.3/32"} {
		rows = append(rows, sqlc.ProjectEgress{Cidr: c, Ports: []int32{}})
	}
	a, targets, project := cidrLaunchRig(t, rows...)
	// A namespace entry too, so discovery is asked.
	id, _ := newUUID()
	a.store.(*memEgressStore).rows = append(a.store.(*memEgressStore).rows,
		sqlc.ProjectEgress{ID: id, ProjectID: project, Kind: egressKindNamespace, Namespace: "media", CreatedBy: testSub})
	svc := make([]egress.Rule, egress.MaxRules)
	for i := range svc {
		svc[i] = egress.Rule{Namespace: "ns" + istr(i), Whole: true}
	}
	targets.set(egress.Resolution{Rules: svc}, nil)
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil {
		t.Fatal(err)
	}
	if len(rules) != egress.MaxRules {
		t.Fatalf("%d rules, want exactly the cap %d", len(rules), egress.MaxRules)
	}
	for i := range 3 {
		if rules[i].CIDR == "" {
			t.Errorf("rule %d is not a CIDR rule: %+v", i, rules[i])
		}
	}
	if len(notices) != 1 || notices[0].Code != NoticeEgressOverCap || !strings.Contains(notices[0].Text, "resolves to 67 rules") ||
		!strings.Contains(notices[0].Text, "namespace ns61") || !strings.Contains(notices[0].Text, "namespace ns63") || strings.Contains(notices[0].Text, "namespace ns60") {
		t.Errorf("notices = %+v", notices)
	}
}

// TestLaunchServiceEgressCIDRFailsClosedOnNodes: custom CIDR rules are built
// only while every node address lies inside the floor. A node added without
// its address in the floor, node addresses that cannot be read, and no reader
// at all each give no custom rule and a notice naming why, and the rest of
// the allow-list still resolves.
func TestLaunchServiceEgressCIDRFailsClosedOnNodes(t *testing.T) {
	t.Parallel()
	rows := []sqlc.ProjectEgress{{Cidr: "192.168.77.0/24", Ports: []int32{}}, {Cidr: "192.168.78.5/32", Ports: []int32{}}}
	for name, c := range map[string]struct {
		ips  func() ([]string, error)
		nilf bool
		text string
	}{
		"a new node outside the floor": {ips: func() ([]string, error) { return []string{"192.168.77.10", "192.168.77.99"}, nil }, text: "192.168.77.99 are outside the CIDR floor"},
		"an external address":          {ips: func() ([]string, error) { return []string{"203.0.113.7"}, nil }, text: "203.0.113.7"},
		"unreadable":                   {ips: func() ([]string, error) { return nil, egress.ErrNotSynced }, text: "cannot be read"},
		"no reader (discovery off)":    {nilf: true, text: "egress discovery is off"},
	} {
		a, targets, project := cidrLaunchRig(t, rows...)
		if c.nilf {
			a.nodeIPs = nil
		} else {
			a.WithNodeIPs(c.ips)
		}
		targets.set(egress.Resolution{Rules: []egress.Rule{{Namespace: "media", Whole: true}}}, nil)
		// A namespace entry, so the discovery rules are asked for too.
		id, _ := newUUID()
		a.store.(*memEgressStore).rows = append(a.store.(*memEgressStore).rows, sqlc.ProjectEgress{ID: id, ProjectID: project, Kind: egressKindNamespace, Namespace: "media", CreatedBy: testSub})
		rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
		if err != nil {
			t.Fatal(err)
		}
		if len(rules) != 1 || rules[0].CIDR != "" || rules[0].Namespace != "media" {
			t.Errorf("%s: rules = %+v, want only the namespace rule", name, rules)
		}
		if len(notices) != 1 || notices[0].Code != NoticeEgressSkipped || !strings.Contains(notices[0].Text, c.text) ||
			!strings.Contains(notices[0].Text, "cidr 192.168.77.0/24") || !strings.Contains(notices[0].Text, "cidr 192.168.78.5/32") {
			t.Errorf("%s: notices = %+v, want one naming both rows and %q", name, notices, c.text)
		}
	}
	// IPv6 and unparsable node addresses do not trip it, and the check runs
	// once per launch however many rows there are.
	calls := 0
	a, _, project := cidrLaunchRig(t, rows...)
	a.WithNodeIPs(func() ([]string, error) { calls++; return []string{"192.168.77.10", "fd00::1"}, nil })
	rules, notices, err := a.LaunchServiceEgress(context.Background(), project)
	if err != nil || len(rules) != 2 || len(notices) != 0 || calls != 1 {
		t.Errorf("covered nodes: %d rules, notices %+v, %d node reads, %v", len(rules), notices, calls, err)
	}
	// No custom rows: the nodes are not read at all.
	b, store, bt, project := launchRig(t, egress.Entry{Namespace: "media"})
	bt.set(egress.Resolution{}, nil)
	_ = store
	b.WithCIDRFloor(testCIDRFloor(t))
	b.WithNodeIPs(func() ([]string, error) { t.Error("nodes read for a project with no custom rows"); return nil, nil })
	if _, _, err := b.LaunchServiceEgress(context.Background(), project); err != nil {
		t.Error(err)
	}
}
