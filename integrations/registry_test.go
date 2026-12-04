package integrations

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

type fake struct{ kind string }

func (f fake) Kind() string                                  { return f.kind }
func (f fake) Display() Display                              { return Display{Name: f.kind} }
func (f fake) Levels() []Level                               { return nil }
func (f fake) Schema(Level) json.RawMessage                  { return nil }
func (f fake) Requires() []Kind                              { return nil }
func (f fake) Validate(context.Context, Level, Config) error { return nil }
func (f fake) Test(context.Context, Host, Config) (TestResult, error) {
	return TestResult{OK: true}, nil
}
func (f fake) AuthModel() AuthModel { return AuthKeys }

type fakeNotifier struct{ fake }

func (fakeNotifier) Notify(context.Context, Host, Config, Notification) error { return nil }

func TestRegistryGet(t *testing.T) {
	r := NewRegistry()
	gh := fake{KindGitHub}
	if err := r.Register(gh); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(fakeNotifier{fake{KindSlack}}); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(KindGitHub)
	if err != nil || got != Integration(gh) {
		t.Fatalf("Get(github) = %v, %v", got, err)
	}
	if _, err := r.Get("pigeon"); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("Get(unknown) err = %v, want ErrUnknownKind", err)
	}
	if got, err := r.Get(KindEmail); err == nil || got != nil {
		t.Errorf("Get of a valid but unregistered kind = %v, %v; want nil and an error", got, err)
	}
	if want := []string{KindGitHub, KindSlack}; !reflect.DeepEqual(r.Kinds(), want) {
		t.Errorf("Kinds = %v, want %v", r.Kinds(), want)
	}
}

func TestRegistryCapabilityAssertion(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(fake{KindGitHub})
	_ = r.Register(fakeNotifier{fake{KindSlack}})
	gh, _ := r.Get(KindGitHub)
	sl, _ := r.Get(KindSlack)
	if _, ok := gh.(Notifier); ok {
		t.Error("github is not a Notifier")
	}
	if _, ok := sl.(Notifier); !ok {
		t.Error("slack should be a Notifier")
	}
}

func TestRegistryRefuses(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(nil); err == nil {
		t.Error("registered nil")
	}
	if err := r.Register(fake{"pigeon"}); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("registered a kind outside the closed set: %v", err)
	}
	if err := r.Register(fake{KindGoogle}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(fake{KindGoogle}); err == nil {
		t.Error("registered a kind twice")
	}
}
