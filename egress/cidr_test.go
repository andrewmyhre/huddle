package egress

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func testFloor(t *testing.T) CIDRFloor {
	t.Helper()
	f, err := NewCIDRFloor([]string{"10.0.0.0/8", "10.96.0.0/12", "172.16.0.0/12", "192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestNewCIDRFloor(t *testing.T) {
	t.Parallel()
	f := testFloor(t)
	want := []string{"0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
		"10.0.0.0/8", "10.96.0.0/12", "172.16.0.0/12", "192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}
	if got := f.Blocks(); !slices.Equal(got, want) {
		t.Errorf("Blocks = %v, want %v", got, want)
	}
	if !f.Enabled() {
		t.Error("a floor with cluster ranges is not enabled")
	}
	empty, err := NewCIDRFloor(nil)
	if err != nil || empty.Enabled() {
		t.Errorf("an empty floor: enabled %v, err %v; want off", empty.Enabled(), err)
	}
	if _, err := empty.BuildCIDR("192.168.77.29/32", "tcp", []int32{80}); !errors.Is(err, ErrCIDRDisabled) {
		t.Errorf("a floor with no cluster ranges built a rule: %v", err)
	}
	for _, bad := range []string{"10.0.0.1/8", "10.0.0.0", "::/0", "x", "10.0.0.0/33", "192.168.77.10/32 "} {
		if bad == "192.168.77.10/32 " { // surrounding space is trimmed, so this one is fine
			if _, err := NewCIDRFloor([]string{bad}); err != nil {
				t.Errorf("floor %q refused: %v", bad, err)
			}
			continue
		}
		if _, err := NewCIDRFloor([]string{bad}); err == nil {
			t.Errorf("floor %q accepted", bad)
		}
	}
	dup, _ := NewCIDRFloor([]string{"127.0.0.0/8", "10.0.0.0/8"})
	if n := len(dup.Blocks()); n != 6 {
		t.Errorf("a repeated block is kept %d times in %v", n, dup.Blocks())
	}
}

func TestBuildCIDR(t *testing.T) {
	t.Parallel()
	f := testFloor(t)
	for name, c := range map[string]struct {
		cidr, proto string
		ports       []int32
		want        CIDRRule
	}{
		"a host": {"192.168.77.29/32", "tcp", []int32{8123},
			CIDRRule{CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{8123}}},
		"a bare address, upper-case protocol, ports sorted and distinct": {" 192.168.77.29 ", "TCP", []int32{8123, 80, 8123},
			CIDRRule{CIDR: "192.168.77.29/32", Protocol: "tcp", Ports: []int32{80, 8123}}},
		"every port, every protocol": {"192.168.78.0/24", "", nil,
			CIDRRule{CIDR: "192.168.78.0/24", Ports: []int32{}}},
		"a protocol alone": {"192.168.78.0/24", "udp", nil,
			CIDRRule{CIDR: "192.168.78.0/24", Protocol: "udp", Ports: []int32{}}},
		"the LAN /24 holds the three nodes": {"192.168.77.0/24", "tcp", []int32{443},
			CIDRRule{CIDR: "192.168.77.0/24", Protocol: "tcp", Ports: []int32{443}, Except: []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}}},
		"the LAN /31 holds none": {"192.168.77.28/31", "", nil, CIDRRule{CIDR: "192.168.77.28/31", Ports: []int32{}}},
		"a /31 over one node": {"192.168.77.10/31", "", nil,
			CIDRRule{CIDR: "192.168.77.10/31", Ports: []int32{}, Except: []string{"192.168.77.10/32"}}},
		"world excepts every floor block": {"0.0.0.0/0", "tcp", []int32{443},
			CIDRRule{CIDR: "0.0.0.0/0", Protocol: "tcp", Ports: []int32{443}, Except: f.Blocks()}},
		"a /8 over the nodes only": {"192.0.0.0/8", "", nil,
			CIDRRule{CIDR: "192.0.0.0/8", Ports: []int32{}, Except: []string{"192.168.77.10/32", "192.168.77.67/32", "192.168.77.68/32"}}},
		"cgnat is not floor":       {"100.64.0.0/10", "", nil, CIDRRule{CIDR: "100.64.0.0/10", Ports: []int32{}}},
		"a /8 over docker's range": {"172.0.0.0/8", "", nil, CIDRRule{CIDR: "172.0.0.0/8", Ports: []int32{}, Except: []string{"172.16.0.0/12"}}},
		"v6 global":                {"2607:6bc0::/48", "tcp", []int32{443}, CIDRRule{CIDR: "2607:6bc0::/48", Protocol: "tcp", Ports: []int32{443}}},
		"v6 host":                  {"2607:6bc0::1", "", nil, CIDRRule{CIDR: "2607:6bc0::1/128", Ports: []int32{}}},
	} {
		got, err := f.BuildCIDR(c.cidr, c.proto, c.ports)
		if err != nil || !rulesEqual(got, c.want) {
			t.Errorf("%s: got %+v, %v; want %+v", name, got, err, c.want)
		}
	}
}

func rulesEqual(a, b CIDRRule) bool {
	return a.CIDR == b.CIDR && a.Protocol == b.Protocol && slices.Equal(a.Ports, b.Ports) && slices.Equal(a.Except, b.Except)
}

func TestBuildCIDRRefusals(t *testing.T) {
	t.Parallel()
	f := testFloor(t)
	seventeen := make([]int32, 17)
	for i := range seventeen {
		seventeen[i] = int32(i + 1)
	}
	for name, c := range map[string]struct {
		cidr, proto string
		ports       []int32
		floor       bool
		text        string
	}{
		"a node":                {"192.168.77.10/32", "", nil, true, "inside 192.168.77.10/32"},
		"another node":          {"192.168.77.68", "tcp", []int32{22}, true, "inside 192.168.77.68/32"},
		"the pod pool":          {"10.0.0.0/8", "", nil, true, "inside 10.0.0.0/8"},
		"inside the pod pool":   {"10.200.1.0/24", "", nil, true, "inside 10.0.0.0/8"},
		"inside the services":   {"10.96.4.2/32", "", nil, true, "inside 10.0.0.0/8"},
		"loopback":              {"127.0.0.1", "", nil, true, "127.0.0.0/8"},
		"docker0 on the host":   {"172.17.0.1", "tcp", []int32{30500}, true, "inside 172.16.0.0/12"},
		"docker user network":   {"172.31.4.0/24", "", nil, true, "inside 172.16.0.0/12"},
		"the docker range":      {"172.16.0.0/12", "", nil, true, "inside 172.16.0.0/12"},
		"link-local, metadata":  {"169.254.169.254/32", "", nil, true, "169.254.0.0/16"},
		"multicast":             {"239.1.1.1/32", "", nil, true, "224.0.0.0/4"},
		"reserved":              {"250.0.0.0/8", "", nil, true, "240.0.0.0/4"},
		"this network":          {"0.0.0.0/8", "", nil, true, "0.0.0.0/8"},
		"not a cidr":            {"lan", "", nil, false, "not a CIDR or an address"},
		"bad prefix":            {"192.168.77.1/33", "", nil, false, "not a CIDR"},
		"host bits":             {"192.168.77.29/24", "", nil, false, "write 192.168.77.0/24"},
		"leading zeros":         {"192.168.077.029/32", "", nil, false, ""},
		"mapped":                {"::ffff:192.168.77.10/128", "", nil, false, "IPv4-mapped"},
		"zone":                  {"fe80::1%eth0", "", nil, false, ""},
		"v6 world":              {"::/0", "", nil, false, "/32 or narrower"},
		"v6 /31":                {"2607:6bc0::/31", "", nil, false, "/32 or narrower"},
		"v6 ula":                {"fd00::/48", "", nil, false, "global unicast"},
		"v6 6to4":               {"2002:c0a8:a::/48", "", nil, false, "6to4 or Teredo"},
		"v6 teredo":             {"2001::/32", "", nil, false, "6to4 or Teredo"},
		"protocol sctp":         {"192.168.77.29/32", "sctp", nil, false, "tcp, udp or empty"},
		"ports need a protocol": {"192.168.77.29/32", "", []int32{80}, false, "need a protocol"},
		"seventeen ports":       {"192.168.77.29/32", "tcp", seventeen, false, "at most 16"},
		"port 0":                {"192.168.77.29/32", "tcp", []int32{0}, false, "port 0"},
		"port 65536":            {"192.168.77.29/32", "tcp", []int32{65536}, false, "port 65536"},
		"negative port":         {"192.168.77.29/32", "udp", []int32{-5}, false, "port -5"},
	} {
		_, err := f.BuildCIDR(c.cidr, c.proto, c.ports)
		var ce *CIDRError
		if !errors.As(err, &ce) {
			t.Errorf("%s: err = %v, want a CIDRError", name, err)
			continue
		}
		if ce.Floor != c.floor || !strings.Contains(ce.Msg, c.text) {
			t.Errorf("%s: floor %v msg %q, want floor %v containing %q", name, ce.Floor, ce.Msg, c.floor, c.text)
		}
	}
	// Exactly 16 ports is allowed.
	if _, err := f.BuildCIDR("192.168.77.29/32", "tcp", seventeen[:16]); err != nil {
		t.Errorf("sixteen ports refused: %v", err)
	}
}

func TestCIDRText(t *testing.T) {
	t.Parallel()
	for want, got := range map[string]string{
		"cidr 192.168.77.29/32":             CIDRText("192.168.77.29/32", "", nil),
		"cidr 192.168.77.29/32 tcp":         CIDRText("192.168.77.29/32", "tcp", nil),
		"cidr 192.168.77.29/32 tcp 80,8123": CIDRText("192.168.77.29/32", "tcp", []int32{80, 8123}),
	} {
		if got != want {
			t.Errorf("CIDRText = %q, want %q", got, want)
		}
	}
}

func TestUncovered(t *testing.T) {
	t.Parallel()
	f := testFloor(t)
	got := f.Uncovered([]string{"192.168.77.10", "192.168.77.67", "10.0.1.28", "172.17.0.1", "192.168.77.99", "fd00::1", "not-an-ip", " 192.168.77.68 ", "8.8.8.8"})
	if want := []string{"192.168.77.99", "8.8.8.8"}; !slices.Equal(got, want) {
		t.Errorf("Uncovered = %v, want %v", got, want)
	}
	if got := f.Uncovered(nil); got != nil {
		t.Errorf("Uncovered(nil) = %v", got)
	}
}
