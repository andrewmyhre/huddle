package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/andrewmyhre/huddle/harness/runtime"
)

// resourceReader is a fake catalog read of an image's pod resources.
type resourceReader struct {
	mu    sync.Mutex
	res   runtime.Resources
	err   error
	asked []string
}

func (r *resourceReader) read(_ context.Context, imageID string) (runtime.Resources, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked = append(r.asked, imageID)
	return r.res, r.err
}

// TestSessionLaunchGetsImageResources: a create launches with its
// image's resources, and a resume reads them again, so an edit applies from
// the next launch (IMM-2619).
func TestSessionLaunchGetsImageResources(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	r := &resourceReader{res: runtime.Resources{MemoryLimit: "4Gi"}}
	rig.api.WithImageResources(r.read)

	c := rig.create(t, "go test ./...")
	rig.waitTurns(t, c.ID, 1)
	if s := rig.launcher.all(); len(s) != 1 || s[0].spec.Resources != (runtime.Resources{MemoryLimit: "4Gi"}) {
		t.Fatalf("create launched %d harnesses, the first with resources %+v", len(s), rig.launcher.all()[0].spec.Resources)
	}
	rig.endIdle(t, c.ID, 0)
	r.mu.Lock()
	r.res = runtime.Resources{MemoryLimit: "6Gi", CPULimit: "3"}
	r.mu.Unlock()
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("resume = %d: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, c.ID, 2)
	s := rig.launcher.all()
	if len(s) != 2 || s[1].spec.Resources != (runtime.Resources{MemoryLimit: "6Gi", CPULimit: "3"}) {
		t.Fatalf("resume launched %d harnesses in all, the second with %+v", len(s), s[len(s)-1].spec.Resources)
	}
	r.mu.Lock()
	asked := len(r.asked)
	r.mu.Unlock()
	if asked != 2 {
		t.Errorf("resources read %d times, want once per launch (2)", asked)
	}
}

// TestSessionLaunchWithoutImageResources: no reader launches with the
// driver's defaults (zero resources).
func TestSessionLaunchWithoutImageResources(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	if got := rig.launcher.all()[0].spec.Resources; !got.IsZero() {
		t.Errorf("launched with resources %+v and no reader", got)
	}
}

// TestSessionLaunchRefusedWhenImageResourcesUnread: a catalog that
// cannot be read refuses the create with 503 and launches nothing, rather
// than starting a pod smaller than its image needs.
func TestSessionLaunchRefusedWhenImageResourcesUnread(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.api.WithImageResources((&resourceReader{err: errors.New("store down")}).read)
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "resources") {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if n := len(rig.launcher.all()); n != 0 {
		t.Errorf("launched %d harnesses", n)
	}
}

// TestSessionOutOfMemory: a harness whose pod the kernel killed for
// memory (the kube exit status "OOMKilled exit 137") ends the session
// with end_reason out_of_memory and an error that says so in words, whether
// it died before Hello (failed) or between turns (idle, still resumable)
// (IMM-2619).
func TestSessionOutOfMemory(t *testing.T) {
	t.Parallel()
	const oom = "kube: harness pod failed: OOMKilled exit 137"
	t.Run("before hello", func(t *testing.T) {
		t.Parallel()
		rig := newConvImages(t)
		rig.launcher.noHello = true
		code, c, body := rig.createWith(t, nil)
		if *code != http.StatusCreated {
			t.Fatalf("create = %d: %s", *code, body)
		}
		waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
		s := rig.launcher.all()[0]
		s.mu.Lock()
		s.exitErr = errors.New(oom)
		s.mu.Unlock()
		s.end(nil)
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
		got := rig.get(t, c.ID).Body.Conversation
		if got.Status != SessionFailed || got.Summary == nil || got.Summary.EndReason != SessionEndOutOfMemory {
			t.Fatalf("status %q, summary %+v; want failed with end_reason out_of_memory", got.Status, got.Summary)
		}
		if !strings.Contains(strings.Join(got.Summary.Errors, "|"), "ran out of memory") {
			t.Errorf("errors = %v, want the agent ran out of memory", got.Summary.Errors)
		}
	})
	t.Run("not an OOM", func(t *testing.T) {
		t.Parallel()
		rig := newConvImages(t)
		rig.launcher.noHello = true
		_, c, _ := rig.createWith(t, nil)
		waitUntil(t, "launched", func() bool { return len(rig.launcher.all()) == 1 })
		s := rig.launcher.all()[0]
		s.mu.Lock()
		s.exitErr = errors.New("kube: harness pod failed: Error exit 1")
		s.mu.Unlock()
		s.end(nil)
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
		got := rig.get(t, c.ID).Body.Conversation
		if got.Summary == nil || got.Summary.EndReason == SessionEndOutOfMemory || strings.Contains(strings.Join(got.Summary.Errors, "|"), "out of memory") {
			t.Errorf("summary = %+v, want no out-of-memory", got.Summary)
		}
	})
	t.Run("between turns", func(t *testing.T) {
		t.Parallel()
		rig := newConvAPIRig(t, nil)
		c := rig.create(t, "go test ./...")
		rig.waitTurns(t, c.ID, 1)
		s := rig.launcher.all()[0]
		s.mu.Lock()
		s.exitErr = errors.New(oom)
		s.mu.Unlock()
		s.end(nil)
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(c.ID) == nil })
		got := rig.get(t, c.ID).Body.Conversation
		if got.Summary == nil || got.Summary.EndReason != SessionEndOutOfMemory || !strings.Contains(strings.Join(got.Summary.Errors, "|"), "ran out of memory") {
			t.Fatalf("summary = %+v, want end_reason out_of_memory and the error", got.Summary)
		}
	})
}

// TestSessionInfraKill (IMM-3202): a harness the cluster killed (evicted,
// OOMKilled, SIGKILLed) after it said Hello ends the session interrupted,
// mid-turn or between turns, with a notice that a message resumes it, and a
// following message resumes it. A harness that crashed on its own, with the
// same shape of exit status but no infrastructure marker, still ends failed.
func TestSessionInfraKill(t *testing.T) {
	t.Parallel()
	kill := func(t *testing.T, rig *convAPIRig, id string, exit error) {
		t.Helper()
		s := rig.launcher.all()[0]
		s.mu.Lock()
		s.exitErr = exit
		s.mu.Unlock()
		s.end(nil)
		waitUntil(t, "session ended", func() bool { return rig.api.runner.activeSession(id) == nil })
	}
	evicted := fmt.Errorf("%w: kube: harness pod failed: Evicted: Error exit 137", runtime.ErrInfraKilled)
	t.Run("mid-turn", func(t *testing.T) {
		t.Parallel()
		rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		c := rig.create(t, "go test ./...")
		waitUntil(t, "turn open", func() bool { r := rig.api.runner.activeSession(c.ID); return r != nil && r.turnOpen() })
		kill(t, rig, c.ID, evicted)
		got := rig.get(t, c.ID).Body.Conversation
		if got.Status != SessionInterrupted || got.Summary == nil || got.Summary.EndReason != SessionEndInfraKilled {
			t.Fatalf("status %q, summary %+v; want interrupted with end_reason infra_killed", got.Status, got.Summary)
		}
		if n := noticesWith(rig.eventsAs(t, "", c.ID), NoticeInfraKilled); n != 1 {
			t.Errorf("%d infra_killed notices, want 1", n)
		}
		rig.plan.mu.Lock()
		rig.plan.hang = nil
		rig.plan.mu.Unlock()
		if rec := rig.send(t, c.ID, "carry on"); rec.Code >= 300 {
			t.Fatalf("resume = %d: %s", rec.Code, rec.Body.String())
		}
		waitUntil(t, "relaunched", func() bool { return len(rig.launcher.all()) == 2 })
	})
	t.Run("OOMKilled between turns", func(t *testing.T) {
		t.Parallel()
		rig := newConvAPIRig(t, nil)
		c := rig.create(t, "go test ./...")
		rig.waitTurns(t, c.ID, 1)
		kill(t, rig, c.ID, fmt.Errorf("%w: kube: harness pod failed: OOMKilled exit 137", runtime.ErrInfraKilled))
		got := rig.get(t, c.ID).Body.Conversation
		if got.Status != SessionInterrupted || got.Summary == nil || got.Summary.EndReason != SessionEndOutOfMemory {
			t.Fatalf("status %q, summary %+v; want interrupted with end_reason out_of_memory", got.Status, got.Summary)
		}
		if errs := strings.Join(got.Summary.Errors, "|"); !strings.Contains(errs, "send a message to resume") || strings.Contains(errs, "ask an administrator") {
			t.Errorf("errors = %q, want the resumable out-of-memory wording", errs)
		}
		if n := noticesWith(rig.eventsAs(t, "", c.ID), NoticeInfraKilled); n != 1 {
			t.Errorf("%d infra_killed notices, want 1", n)
		}
	})
	t.Run("a crash is failed", func(t *testing.T) {
		t.Parallel()
		rig := newConvAPIRig(t, &sessionPlan{hang: map[int]bool{1: true}})
		c := rig.create(t, "go test ./...")
		waitUntil(t, "turn open", func() bool { r := rig.api.runner.activeSession(c.ID); return r != nil && r.turnOpen() })
		kill(t, rig, c.ID, errors.New("kube: harness pod failed: Error exit 1"))
		got := rig.get(t, c.ID).Body.Conversation
		if got.Status != SessionFailed {
			t.Fatalf("status %q, want failed", got.Status)
		}
	})
}

// noticesWith counts the notice events whose payload carries code.
func noticesWith(evs []LabEvent, code string) int {
	n := 0
	for _, b := range ofKind(evs, noticeEventKind) {
		if strings.Contains(b, `"`+code+`"`) {
			n++
		}
	}
	return n
}
