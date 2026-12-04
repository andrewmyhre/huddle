package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/andrewmyhre/huddle/integrations"
)

// IMM-3030: every launch asks each integrations.SessionMounter for the
// project's mounts and puts them in runtime.Spec.Mounts.

// mounterStub is a kind that mounts what a test sets. It stands in for the
// volumes kind, whose own mounts are tested in integrations/volumes.
type mounterStub struct {
	mu     sync.Mutex
	mounts []integrations.Mount
	err    error
	calls  []integrations.Call
}

func (*mounterStub) Kind() string                              { return integrations.KindSlack }
func (*mounterStub) Display() integrations.Display             { return integrations.Display{} }
func (*mounterStub) Levels() []integrations.Level              { return nil }
func (*mounterStub) Schema(integrations.Level) json.RawMessage { return nil }
func (*mounterStub) Requires() []integrations.Kind             { return nil }
func (*mounterStub) Validate(context.Context, integrations.Level, integrations.Config) error {
	return nil
}
func (*mounterStub) Test(context.Context, integrations.Host, integrations.Config) (integrations.TestResult, error) {
	return integrations.TestResult{}, nil
}
func (*mounterStub) AuthModel() integrations.AuthModel { return integrations.AuthKeys }

func (m *mounterStub) SessionMounts(_ context.Context, _ integrations.Host, c integrations.Call) ([]integrations.Mount, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, c)
	return m.mounts, m.err
}

func (m *mounterStub) set(ms []integrations.Mount, err error) {
	m.mu.Lock()
	m.mounts, m.err = ms, err
	m.mu.Unlock()
}

func mountsOf(names ...string) []integrations.Mount {
	var out []integrations.Mount
	for _, n := range names {
		out = append(out, integrations.Mount{Name: n, ClaimName: "project-x-vol-" + n, Path: "/mnt/" + n})
	}
	return out
}

func registryOf(t *testing.T, kinds ...integrations.Integration) *integrations.Registry {
	t.Helper()
	reg := integrations.NewRegistry()
	for _, k := range kinds {
		if err := reg.Register(k); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

// A created session and a resumed one get the project's mounts as they are at
// each launch: a volume taken out is not mounted by the next one.
// Kills: skipping withMounts in resume (assertion on the second spec's mounts);
// withMounts not setting p.mounts, or the spec not carrying them (assertion).
func TestCreateAndResumeGetTheProjectsMounts(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	stub := &mounterStub{}
	stub.set(mountsOf("data", "cache"), nil)
	rig.api.WithSessionMounters(registryOf(t, stub), nil)

	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	// A volume is taken out; the next resume does not mount it.
	rig.endIdle(t, c.ID, 1)
	stub.set(mountsOf("data"), nil)
	if rec := rig.send(t, c.ID, "third"); rec.Code != http.StatusAccepted {
		t.Fatalf("second resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 3)

	s := rig.launcher.all()
	if len(s) != 3 {
		t.Fatalf("launched %d harnesses, want 3", len(s))
	}
	if want := mountsOf("data", "cache"); !reflect.DeepEqual(s[0].spec.Mounts, want) || !reflect.DeepEqual(s[1].spec.Mounts, want) {
		t.Errorf("create mounts %+v, resume mounts %+v; want both %+v", s[0].spec.Mounts, s[1].spec.Mounts, want)
	}
	if want := mountsOf("data"); !reflect.DeepEqual(s[2].spec.Mounts, want) {
		t.Errorf("mounts after a volume was taken out = %+v, want %+v", s[2].spec.Mounts, want)
	}
	stub.mu.Lock()
	defer stub.mu.Unlock()
	if len(stub.calls) != 3 || stub.calls[0].ProjectID != rig.project {
		t.Errorf("mounter calls = %+v, want one per launch for the project %s", stub.calls, rig.project)
	}
}

// A dispatched sub-agent gets the same mounts as its parent.
// Kills: the child plan not calling withMounts (createPlan) (assertion).
func TestSubAgentGetsTheProjectsMounts(t *testing.T) {
	t.Parallel()
	rig := newDispatchAPIRig(t, nil)
	stub := &mounterStub{}
	stub.set(mountsOf("data"), nil)
	rig.api.WithSessionMounters(registryOf(t, stub), nil)
	sendDispatch(rig.ps, "d1", "work")
	rig.ps.waitResult(t, "d1")
	rig.child(t)
	waitUntil(t, "the child's launch", func() bool { return len(rig.launcher.all()) == 2 })
	s := rig.launcher.all()
	if want := mountsOf("data"); !reflect.DeepEqual(s[1].spec.Mounts, want) {
		t.Errorf("the sub-agent's mounts = %+v, want %+v", s[1].spec.Mounts, want)
	}
}

// A mounter that fails refuses the launch: a session must not run without a
// volume it was meant to have.
// Kills: withMounts logging the error and launching without mounts (assertion
// on the status and the launch count).
func TestMountsFailureRefusesCreateAndResume(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	stub := &mounterStub{}
	rig.api.WithSessionMounters(registryOf(t, stub), nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	stub.set(nil, errors.New("the cluster is down"))
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 1 {
		t.Errorf("%d harnesses launched, want only the first", n)
	}
}

// Without a registry, or with kinds that mount nothing, launches carry none.
func TestNoMountersLaunchWithoutMounts(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if m := rig.launcher.all()[0].spec.Mounts; len(m) != 0 {
		t.Errorf("mounts = %+v, want none", m)
	}
}
