package testdb

import (
	"regexp"
	"testing"
	"time"
)

// Names must be valid lower-case identifiers, under Postgres' 63 byte cap,
// and differ by process and by random part, because up to five pipelines
// share one server.
func TestNameShape(t *testing.T) {
	re := regexp.MustCompile(`^huddle_t(pl)?_[0-9]+_[0-9]+_[0-9a-f]{16}$`)
	a := Name("huddle_tpl", 1700000000, 4242, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	if !re.MatchString(a) {
		t.Fatalf("name %q does not match %v", a, re)
	}
	if len(a) > 63 {
		t.Fatalf("name %q is %d bytes, over the 63 byte limit", a, len(a))
	}
	if a != "huddle_tpl_1700000000_4242_0102030405060708" {
		t.Fatalf("name = %q", a)
	}
	if b := Name("huddle_tpl", 1700000000, 4243, []byte{1, 2, 3, 4, 5, 6, 7, 8}); a == b {
		t.Fatal("two pids gave one name")
	}
	if b := Name("huddle_tpl", 1700000000, 4242, []byte{1, 2, 3, 4, 5, 6, 7, 9}); a == b {
		t.Fatal("two random parts gave one name")
	}
	n1, err := newName("huddle_t")
	if err != nil {
		t.Fatal(err)
	}
	n2, _ := newName("huddle_t")
	if n1 == n2 || !re.MatchString(n1) {
		t.Fatalf("newName gave %q and %q", n1, n2)
	}
}

// The sweep drops only databases this package made and only once they are
// over an hour old: a live run's database (young), another tool's database
// and an old-format name must all be left alone.
func TestLeakedSelectsOnlyOldDatabasesOfThisPackage(t *testing.T) {
	now := time.Unix(1700010000, 0)
	old := Name("huddle_t", now.Add(-61*time.Minute).Unix(), 1, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	oldTpl := Name("huddle_tpl", now.Add(-3*time.Hour).Unix(), 2, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	young := Name("huddle_t", now.Add(-59*time.Minute).Unix(), 3, []byte{1, 2, 3, 4, 5, 6, 7, 8})
	all := []string{old, oldTpl, young, "huddle", "postgres", "huddle_t_4242_0102030405060708", "huddle_t_1_2_zz"}
	got := leaked(all, now)
	if len(got) != 2 || got[0] != old || got[1] != oldTpl {
		t.Fatalf("leaked = %v, want [%s %s]", got, old, oldTpl)
	}
}

func TestStatsWithoutClones(t *testing.T) {
	if got := New(nil).Stats(); got != "testdb: no clones" {
		t.Fatalf("Stats = %q", got)
	}
}

func TestCloneConfigCapsThePool(t *testing.T) {
	cfg, err := cloneConfig("postgres://u:p@localhost:5432/huddle_test")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 4 {
		t.Fatalf("MaxConns = %d, want 4", cfg.MaxConns)
	}
	if c := withDatabase(cfg, "huddle_t_x"); c.MaxConns != 4 {
		t.Fatalf("withDatabase dropped the cap: MaxConns = %d", c.MaxConns)
	}
}
