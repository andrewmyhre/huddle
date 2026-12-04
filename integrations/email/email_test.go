package email

import (
	"context"
	"errors"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// The kind registers (its closed-set name, no level, no requirement), reads
// whatever the reader says, and says where it is edited.
func TestEmailKind(t *testing.T) {
	t.Parallel()
	read := func(_ context.Context, org string) (integrations.OrganizationState, bool, error) {
		return integrations.OrganizationState{ID: org, Enabled: true}, true, nil
	}
	i := New(read)
	reg := integrations.NewRegistry()
	if err := reg.Register(i); err != nil {
		t.Fatal(err)
	}
	if got, _ := reg.Get(integrations.KindEmail); got == nil || got.Kind() != "email" || len(got.Levels()) != 0 || len(got.Requires()) != 0 {
		t.Errorf("registered kind = %+v", got)
	}
	st, ok, err := i.OrganizationState(context.Background(), "org-1")
	if err != nil || !ok || st.ID != "org-1" || !st.Enabled {
		t.Errorf("state = %+v %v %v", st, ok, err)
	}
	if i.ManagedPath() != "/api/v1/orgs/{orgID}/email" {
		t.Errorf("ManagedPath = %q", i.ManagedPath())
	}
	if _, isDescriber := integrations.Integration(i).(integrations.SessionDescriber); isDescriber {
		t.Error("email must add no session.md line")
	}
}

func TestEmailKindWithoutReaderOrWithFailingReader(t *testing.T) {
	t.Parallel()
	if _, ok, err := New(nil).OrganizationState(context.Background(), "o"); ok || err != nil {
		t.Errorf("no reader = %v %v, want not configured", ok, err)
	}
	boom := errors.New("boom")
	_, _, err := New(func(context.Context, string) (integrations.OrganizationState, bool, error) {
		return integrations.OrganizationState{}, false, boom
	}).OrganizationState(context.Background(), "o")
	if !errors.Is(err, boom) {
		t.Errorf("reader error = %v", err)
	}
}
