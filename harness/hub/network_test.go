package hub

import (
	"context"
	"errors"
	"testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// updatingDriver is a fakeDriver that can change a launch's network policy.
type updatingDriver struct {
	*fakeDriver
	launch string
	spec   runtime.Spec
	err    error
	calls  int
}

func (d *updatingDriver) UpdatePolicy(_ context.Context, launchID string, spec runtime.Spec) error {
	d.calls++
	d.launch, d.spec = launchID, spec
	return d.err
}

// checkedDriver is an updatingDriver that has checked whether it may.
type checkedDriver struct {
	*updatingDriver
	on bool
}

func (d *checkedDriver) PolicyUpdatesEnabled() bool { return d.on }

// IMM-2771: UpdateNetwork hands the spec to the driver under the session's
// own launch id; a driver with no policy to change accepts and does nothing;
// an ended session refuses.
func TestUpdateNetwork(t *testing.T) {
	t.Run("driver", func(t *testing.T) {
		th := startHub(t)
		d := &updatingDriver{fakeDriver: th.driver}
		th.hub.driver = d
		sess, err := th.hub.Launch(context.Background(), Spec{})
		if err != nil {
			t.Fatal(err)
		}
		want := runtime.Spec{InternetEgress: true, ProjectID: "p"}
		if err := sess.UpdateNetwork(context.Background(), want); err != nil {
			t.Fatal(err)
		}
		if d.calls != 1 || d.launch != sess.ID() || d.spec.ProjectID != "p" || !d.spec.InternetEgress {
			t.Errorf("driver saw %d calls, launch %q, spec %+v", d.calls, d.launch, d.spec)
		}
		d.err = errors.New("refused")
		if err := sess.UpdateNetwork(context.Background(), want); err == nil || err.Error() != "refused" {
			t.Errorf("driver error = %v", err)
		}
	})
	t.Run("no policy to change", func(t *testing.T) {
		th := startHub(t)
		sess, err := th.hub.Launch(context.Background(), Spec{})
		if err != nil {
			t.Fatal(err)
		}
		if sess.NetworkUpdatesLive() {
			t.Error("a driver without policies reports live updates")
		}
		if err := sess.UpdateNetwork(context.Background(), runtime.Spec{}); !errors.Is(err, runtime.ErrPolicyUpdatesUnavailable) {
			t.Errorf("a driver without policies answered %v", err)
		}
	})
	t.Run("checked off", func(t *testing.T) {
		th := startHub(t)
		d := &checkedDriver{updatingDriver: &updatingDriver{fakeDriver: th.driver}}
		th.hub.driver = d
		sess, err := th.hub.Launch(context.Background(), Spec{})
		if err != nil {
			t.Fatal(err)
		}
		if sess.NetworkUpdatesLive() {
			t.Error("live updates reported though the driver found it may not")
		}
		if err := sess.UpdateNetwork(context.Background(), runtime.Spec{}); !errors.Is(err, runtime.ErrPolicyUpdatesUnavailable) || d.calls != 0 {
			t.Errorf("answered %v after %d driver calls", err, d.calls)
		}
		d.on = true
		if !sess.NetworkUpdatesLive() {
			t.Error("live updates not reported once the driver may")
		}
		if err := sess.UpdateNetwork(context.Background(), runtime.Spec{}); err != nil || d.calls != 1 {
			t.Errorf("answered %v after %d driver calls", err, d.calls)
		}
	})
	t.Run("ended", func(t *testing.T) {
		th := startHub(t)
		d := &updatingDriver{fakeDriver: th.driver}
		th.hub.driver = d
		sess, err := th.hub.Launch(context.Background(), Spec{})
		if err != nil {
			t.Fatal(err)
		}
		if err := sess.Stop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := sess.UpdateNetwork(context.Background(), runtime.Spec{}); !errors.Is(err, ErrNotConnected) {
			t.Errorf("UpdateNetwork after the end = %v", err)
		}
		if d.calls != 0 {
			t.Error("an ended session reached the driver")
		}
	})
}
