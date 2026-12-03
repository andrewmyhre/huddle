package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestIdentityAddressFor(t *testing.T) {
	t.Parallel()
	plain := Identity{Address: "huddle@acme.test"}
	if got, err := plain.AddressFor("roadmap", "acme"); err != nil || got != "huddle@acme.test" {
		t.Errorf("no domain = %q, %v", got, err)
	}
	dom := Identity{Address: "huddle@acme.test", Domain: "mail.acme.test"}
	if got, err := dom.AddressFor("roadmap", "acme"); err != nil || got != "roadmap.acme@mail.acme.test" {
		t.Errorf("default template = %q, %v", got, err)
	}
	custom := Identity{Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{org}+{project}"}
	if got, err := custom.AddressFor("roadmap", "acme"); err != nil || got != "acme+roadmap@mail.acme.test" {
		t.Errorf("custom template = %q, %v", got, err)
	}
	for _, bad := range [][2]string{{"Road Map", "acme"}, {"roadmap", "a@b"}, {"", "acme"}, {"road\r\nmap", "acme"}, {"roadmap", "-acme"}} {
		if _, err := dom.AddressFor(bad[0], bad[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("AddressFor(%q, %q) = %v, want ErrInvalid", bad[0], bad[1], err)
		}
	}
	// A rendering that cannot be a local part.
	dots := Identity{Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}."}
	if _, err := dots.AddressFor("roadmap", "acme"); err == nil {
		t.Error("a trailing dot local part was accepted")
	}
	dd := Identity{Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}..{org}"}
	if _, err := dd.AddressFor("roadmap", "acme"); err == nil {
		t.Error("a double dot local part was accepted")
	}
	lead := Identity{Address: "huddle@acme.test", Domain: "mail.acme.test", Template: ".{project}"}
	if _, err := lead.AddressFor("roadmap", "acme"); err == nil {
		t.Error("a leading dot local part was accepted")
	}
	// A local part over 64 bytes falls back to the organization's address.
	if got, err := dom.AddressFor(strings.Repeat("p", 40), strings.Repeat("o", 30)); err != nil || got != "huddle@acme.test" {
		t.Errorf("71 byte local part = %q, %v, want the fallback address", got, err)
	}
	// 64 bytes exactly is fine, 65 falls back.
	one := Identity{Address: "h@acme.test", Domain: "mail.acme.test", Template: "{project}"}
	if got, err := one.AddressFor(strings.Repeat("p", 64), "o"); err != nil || got != strings.Repeat("p", 64)+"@mail.acme.test" {
		t.Errorf("64 bytes = %q, %v", got, err)
	}
	if got, err := one.AddressFor(strings.Repeat("p", 65), "o"); err != nil || got != "h@acme.test" {
		t.Errorf("65 bytes = %q, %v, want the fallback address", got, err)
	}
}

func TestIdentityValidate(t *testing.T) {
	t.Parallel()
	ok := Identity{Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}.{org}"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("control: %v", err)
	}
	if err := (Identity{Address: "huddle@acme.test"}).Validate(); err != nil {
		t.Errorf("address only: %v", err)
	}
	if err := (Identity{Address: "huddle@acme.test", Domain: "mail.acme.test"}).Validate(); err != nil {
		t.Errorf("domain with the default template: %v", err)
	}
	if err := (Identity{Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}.{team}"}).Validate(); err == nil || !strings.Contains(err.Error(), "unknown placeholder {team}") {
		t.Errorf("unknown placeholder: %v", err)
	}
	for name, id := range map[string]Identity{
		"bad address":             {Address: "nobody"},
		"address with a name":     {Address: "A <a@acme.test>"},
		"template without domain": {Address: "huddle@acme.test", Template: "{project}"},
		"bad domain":              {Address: "huddle@acme.test", Domain: "Mail.Acme"},
		"domain with a path":      {Address: "huddle@acme.test", Domain: "acme.test/x"},
		"single label domain":     {Address: "huddle@acme.test", Domain: "localhost"},
		"unknown placeholder":     {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}.{team}"},
		"unmatched brace":         {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}.{org"},
		"no project":              {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{org}"},
		"upper case":              {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}.Org"},
		"at sign":                 {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}@x"},
		"space":                   {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project} {org}"},
		"template too long":       {Address: "huddle@acme.test", Domain: "mail.acme.test", Template: "{project}" + strings.Repeat("x", 60)},
	} {
		if err := id.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Validate = %v, want ErrInvalid", name, err)
		}
	}
}

func TestFakeRecordsAndFails(t *testing.T) {
	t.Parallel()
	f := &Fake{}
	if _, err := f.Send(context.Background(), goodMessage()); err != nil {
		t.Fatal(err)
	}
	bad := goodMessage()
	bad.Subject = "x\ny"
	if _, err := f.Send(context.Background(), bad); !errors.Is(err, ErrInvalid) {
		t.Errorf("the fake accepted an invalid message: %v", err)
	}
	if len(f.Sent()) != 1 {
		t.Errorf("%d recorded", len(f.Sent()))
	}
	boom := errors.New("boom")
	f.Err = boom
	if _, err := f.Send(context.Background(), goodMessage()); !errors.Is(err, boom) || len(f.Sent()) != 1 {
		t.Errorf("err = %v, recorded %d", err, len(f.Sent()))
	}
	if Redact(errors.New("a secret b"), "secret", "") != "a [redacted] b" {
		t.Error("Redact")
	}
}
