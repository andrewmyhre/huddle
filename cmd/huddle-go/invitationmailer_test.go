package main

import (
	"strings"
	"testing"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/andrewmyhre/huddle/settings"
)

// TestInvitationMailerNeedsTheWholeConfiguration (IMM-2690): the sender is
// built only from the public address, the region and both halves of the SES
// credential; anything less is the zero mailer (invitations show "email not
// configured") and says why in the log, and no log line holds the secret.
func TestInvitationMailerNeedsTheWholeConfiguration(t *testing.T) {
	full := settings.Config{PublicURL: "https://huddle.example", InviteEmailFrom: "rik@immutablesoftware.dev", SESRegion: "us-east-1", SESAccessKeyID: "AKIDEXAMPLE", SESSecretAccessKey: "sekret-value"}
	cases := []struct {
		name    string
		mutate  func(*settings.Config)
		on      bool
		logWant string
	}{
		{"all set", func(*settings.Config) {}, true, "invitation emails are on"},
		{"nothing set", func(c *settings.Config) { c.SESRegion, c.SESAccessKeyID, c.SESSecretAccessKey = "", "", "" }, false, "invitation emails are off: no Amazon SES credential"},
		{"no public address", func(c *settings.Config) { c.PublicURL = "" }, false, "HUDDLE_PUBLIC_URL is not set"},
		{"no secret", func(c *settings.Config) { c.SESSecretAccessKey = "" }, false, "incomplete or wrong"},
		{"no key id", func(c *settings.Config) { c.SESAccessKeyID = "" }, false, "incomplete or wrong"},
		{"no region", func(c *settings.Config) { c.SESRegion = "" }, false, "incomplete or wrong"},
		{"bad region", func(c *settings.Config) { c.SESRegion = "nowhere" }, false, "incomplete or wrong"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := full
			tc.mutate(&cfg)
			core, logs := observer.New(zap.InfoLevel)
			m := invitationMailer(cfg, zap.New(core))
			if (m.Sender != nil) != tc.on {
				t.Fatalf("sender built = %v, want %v", m.Sender != nil, tc.on)
			}
			if tc.on && (m.From != "rik@immutablesoftware.dev" || m.PublicURL != "https://huddle.example" || len(m.Secrets) != 2) {
				t.Errorf("mailer = %+v, want From, PublicURL and both secrets", m)
			}
			if !tc.on && (m.From != "" || m.PublicURL != "") {
				t.Errorf("mailer = %+v, want the zero mailer", m)
			}
			var all strings.Builder
			for _, e := range logs.All() {
				all.WriteString(e.Message)
				for _, f := range e.Context {
					all.WriteString(" " + f.String)
				}
			}
			if !strings.Contains(all.String(), tc.logWant) {
				t.Errorf("log %q lacks %q", all.String(), tc.logWant)
			}
			for _, secret := range []string{"AKIDEXAMPLE", "sekret-value"} {
				if strings.Contains(all.String(), secret) {
					t.Errorf("log holds the credential %q", secret)
				}
			}
		})
	}
}
