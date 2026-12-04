package email

import (
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// The kind registers with an organization-level schema, no requirement and
// the route that edits it.
func TestEmailKind(t *testing.T) {
	t.Parallel()
	i := New()
	reg := integrations.NewRegistry()
	if err := reg.Register(i); err != nil {
		t.Fatal(err)
	}
	got, _ := reg.Get(integrations.KindEmail)
	if got == nil || got.Kind() != "email" || len(got.Levels()) != 1 || got.Levels()[0] != integrations.LevelOrg || len(got.Requires()) != 0 {
		t.Errorf("registered kind = %+v", got)
	}
	if i.ManagedPath() != "/api/v1/orgs/{orgID}/email" {
		t.Errorf("ManagedPath = %q", i.ManagedPath())
	}
	if _, isDescriber := integrations.Integration(i).(integrations.SessionDescriber); isDescriber {
		t.Error("email must add no session.md line")
	}
}

// The two secrets are the schema's write-only properties and nothing else is.
func TestEmailSchemaSecrets(t *testing.T) {
	t.Parallel()
	reg := integrations.NewRegistry()
	if err := reg.Register(New()); err != nil {
		t.Fatal(err)
	}
	sc, ok := reg.Schema(integrations.KindEmail, integrations.LevelOrg)
	if !ok {
		t.Fatal("no org schema")
	}
	secrets := sc.SecretNames()
	if len(secrets) != 2 || secrets[0] != "ses_secret_access_key" || secrets[1] != "smtp_password" {
		t.Errorf("secrets = %v", secrets)
	}
}
