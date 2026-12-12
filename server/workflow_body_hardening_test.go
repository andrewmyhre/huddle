package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// For-each body hardening (IMM-3241) over the in-memory store: an item over
// the item cap, yields over the output cap, a crash inside a body's item run,
// a crash right after the for-each's execution began, a cancel with a body
// inside a body, and the yields of a parallel group in seq order.
// workflow_body_hardening_db_test.go runs all but the parallel group over
// Postgres, with the item cut of the run read.

// restartEngine stops the engine without touching a row, as a crash does, and
// begins a new one on the same store and sessions.
func (f *noticeFix) restartEngine() {
	f.t.Helper()
	f.stop()
	f.eng.Wait()
	ctx, cancel := context.WithCancel(context.Background())
	f.t.Cleanup(cancel)
	f.eng = &WorkflowEngine{
		q: f.store, steps: f.sess, log: zap.NewNop(), active: map[pgtype.UUID]context.CancelCauseFunc{}, noticed: map[pgtype.UUID]struct{}{},
		may: func(context.Context, string, pgtype.UUID, Permission) bool { return true },
	}
	if err := f.eng.Begin(ctx); err != nil {
		f.t.Fatal(err)
	}
}

// titledSplit answers Split with a title and the ids, and every other step Ok.
func titledSplit(title string, ids ...string) func(string, int) StepResult {
	return func(step string, n int) StepResult {
		if step == "Split" {
			b, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"title": title, "ids": ids}})
			return StepResult{Succeeded: true, Output: b}
		}
		return answerWith("Ok")
	}
}

// scopedBodyFlow is Split, then Each over Split's ids, whose body B reads the
// item and Split's title.
func scopedBodyFlow() WorkflowRunSnapshot {
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	withBody(&top, "Each", wf(flowSpec{names: []string{"B"}, prompts: map[string]string{"B": "{{item}} of {{steps.split.output.title}}"}}), "steps.split.output.ids", 1)
	return top
}

// setSplitTitle rewrites Split's stored output, as nothing in a run does: a
// restart that worked the scope out again would see it.
func (f *noticeFix) setSplitTitle(run pgtype.UUID, title string) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	f.store.steps[run][0].Output = []byte(`{"answer":"Ok","output":{"title":"` + title + `","ids":["i0","i1"]}}`)
}

// An item over 64 KiB fails the step before any child starts, with the item
// and its size, rather than failing the child's insert on the item CHECK. An
// item is part of a stored output, which has its own cap, so the list is put
// in Split's row by hand.
func TestForEachBodyItemOverTheCapFailsTheStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, answers(nil))
	top := bodyFlow(1)
	id := f.insertSnap(top, nil, RunRunning)
	p := f.begun(id, top, "Split", kindPrompt, 0, pgtype.UUID{})
	big, _ := json.Marshal(map[string]any{"answer": "Ok", "output": map[string]any{"ids": []string{"small", strings.Repeat("x", 70000)}}})
	f.ended(p, "Any", string(big))
	if err := f.eng.Begin(f.ctx); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "item 1 takes 69 KiB, over the 64 KiB one item of a for-each body may take") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	if n := len(f.childrenOf(id)); n != 0 {
		t.Fatalf("%d children, want none", n)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:failed:"})
}

// Yields still over the output cap without their outputs fail the step with a
// reason, and no output, rather than failing the write on the output CHECK.
func TestYieldsOverTheCapWithoutOutputsFailTheStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, splitWith(itemNames(maxForEachItems), func(step string, n int) StepResult {
		if strings.HasPrefix(step, "D") {
			if n%3 == 0 {
				return answerWith("Done")
			}
			return answerWith("Again")
		}
		return answerWith("Ok")
	}))
	// Four yielding steps of 90 characters, three rounds each, in 50 items:
	// 600 entries of about 140 bytes.
	long := func(c string) string { return c + strings.Repeat("y", 89) }
	a, b, c, d := long("A"), long("B"), long("C"), long("D")
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	body := wf(flowSpec{names: []string{a, b, c, d}, answers: map[string][]string{d: {"Again", "Done"}},
		links: []string{a + ":*>" + b, b + ":*>" + c, c + ":*>" + d, d + ":Again>" + a, d + ":Done>END"}})
	markYield(&body, a, b, c, d)
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	r := f.status(id)
	if r.Status != RunFailed || !strings.Contains(r.Error, "its 600 yields take") || !strings.Contains(r.Error, "even without their outputs, over the 64 KiB") {
		t.Fatalf("run is %s: %q", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:failed:"})
	f.store.mu.Lock()
	out := f.store.steps[id][1].Output
	f.store.mu.Unlock()
	if out != nil {
		t.Fatalf("the failed step stored %d bytes of output, want none", len(out))
	}
}

// A crash inside a body's item run, with its prompt step running: on boot the
// step is resumed in the session it had, with no second launch, and the items
// still read the scope the for-each froze before the crash.
func TestBodyItemCrashResumesTheRunningStep(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, titledSplit("LIVE", "i0", "i1"))
	f.sess.block = "B"
	id := f.insertSnap(scopedBodyFlow(), nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("item 0's B is in its session", func() bool {
		f.sess.mu.Lock()
		defer f.sess.mu.Unlock()
		return f.sess.calls["B"] >= 1
	})
	f.stop()
	f.eng.Wait()
	kids := f.itemsOf(id)
	if len(kids) != 1 || !isOpen(kids[0].Status) {
		t.Fatalf("children = %+v, want item 0 open", kids)
	}
	eq(t, f.rowsOf(kids[0].ID), []string{"B@:running:"})
	session := f.session(kids[0].ID, 0)
	f.setSplitTitle(id, "CHANGED")
	f.sess.mu.Lock()
	f.sess.block = ""
	f.sess.mu.Unlock()
	f.restartEngine()
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any"})
	// One execution and one session for item 0's B; one launch per item.
	eq(t, f.rowsOf(kids[0].ID), []string{"B@:finished:Any"})
	if got := f.session(kids[0].ID, 0); got != session {
		t.Fatalf("item 0's B is in session %s, want %s from before the crash", uuidString(got), uuidString(session))
	}
	eq(t, f.headsOf("B"), []string{"i0 of LIVE", "i1 of LIVE"})
	if sc := f.scopeOfExec(id, 1); !strings.Contains(string(sc["split"]), "LIVE") {
		t.Fatalf("scope = %s", sc["split"])
	}
}

// A crash right after the for-each's execution began, before its first child
// was made: the scope is the one the real beginKindExecution stored, and on
// boot the items are made and read it, not a scope worked out again.
func TestBodyCrashAfterTheForEachBeganRestarts(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, titledSplit("LIVE", "i0", "i1"))
	var once sync.Once
	f.store.failChild = func(sqlc.InsertChildWorkflowRunParams) error {
		crashed := false
		once.Do(func() { f.stop(); crashed = true })
		if crashed {
			return context.Canceled
		}
		return nil
	}
	id := f.insertSnap(scopedBodyFlow(), nil, RunPending)
	f.run(id)
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:running:"})
	if n := len(f.childrenOf(id)); n != 0 {
		t.Fatalf("%d children before the restart, want none", n)
	}
	sc := f.scopeOfExec(id, 1)
	eq(t, scopeKeys(sc), []string{"split"})
	if !strings.Contains(string(sc["split"]), "LIVE") {
		t.Fatalf("scope = %s", sc["split"])
	}
	f.setSplitTitle(id, "CHANGED")
	f.restartEngine()
	f.eng.Wait()
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	eq(t, f.rowsOf(id), []string{"Split@:finished:Any", "Each@:finished:Any"})
	eq(t, f.headsOf("B"), []string{"i0 of LIVE", "i1 of LIVE"})
	if n := len(f.childrenOf(id)); n != 2 {
		t.Fatalf("%d children, want 2", n)
	}
}

// Cancelling the top run with a body inside a body ends every run of the tree,
// both levels of items included, closes their steps and stops the session in
// flight; no later item is made.
func TestForEachNestedBodyCancelCascades(t *testing.T) {
	t.Parallel()
	f := newNoticeFix(t, func(step string, n int) StepResult {
		switch step {
		case "Split":
			return idsResult("a", "b")
		case "Sub":
			return idsResult("x", "y")
		}
		return answerWith("Ok")
	})
	f.sess.block = "Leaf"
	top := wf(flowSpec{names: []string{"Split", "Each", "After"}, links: []string{"Split:*>Each", "Each:*>After"}})
	outer := wf(flowSpec{names: []string{"Sub", "Inner"}, links: []string{"Sub:*>Inner"}})
	withBody(&outer, "Inner", wf(flowSpec{names: []string{"Leaf"}}), "steps.sub.output.ids", 1)
	withBody(&top, "Each", outer, "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	if err := f.eng.Start(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.waitUntil("the inner item's Leaf began", func() bool {
		f.sess.mu.Lock()
		defer f.sess.mu.Unlock()
		return f.sess.calls["Leaf"] >= 1
	})
	if _, err := f.store.CancelWorkflowRunByEngine(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := f.eng.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	f.eng.Wait()
	f.store.mu.Lock()
	depths := map[int32]int{}
	for _, r := range f.store.runs {
		depths[r.Depth]++
		if r.Status != RunCancelled {
			t.Errorf("the run at depth %d is %s", r.Depth, r.Status)
		}
		for _, s := range f.store.steps[r.ID] {
			if isOpen(s.Status) {
				t.Errorf("step %s of the run at depth %d is still %s", s.StepName, r.Depth, s.Status)
			}
		}
	}
	f.store.mu.Unlock()
	if len(depths) != 3 || depths[0] != 1 || depths[1] != 1 || depths[2] != 1 {
		t.Fatalf("runs by depth = %v, want the top, one outer item and one inner item", depths)
	}
	if got := f.eng.tree.held(id); got != 0 {
		t.Fatalf("%d session slots held", got)
	}
	f.sess.mu.Lock()
	defer f.sess.mu.Unlock()
	if len(f.sess.stopped) == 0 {
		t.Fatal("the Leaf session in flight was not stopped")
	}
	if f.sess.calls["After"] != 0 {
		t.Fatal("After ran after the cancel")
	}
}

// Two yielding branches of a parallel group: an item's entries are in seq
// order, the order the branches began, not the order they finished.
func TestYieldParallelBranchesInSeqOrder(t *testing.T) {
	t.Parallel()
	// B began first; it finishes after C: B waits until C's execution is
	// stored finished, which the store signals (IMM-3240), not a sleep.
	cDone := make(chan struct{}, 2)
	f := newNoticeFix(t, splitWith([]string{"a", "b"}, func(step string, n int) StepResult {
		if step == "B" {
			select {
			case <-cDone:
			case <-time.After(10 * time.Second):
				return StepResult{Error: "C never finished"}
			}
		}
		return answerWith(step)
	}))
	f.eng.q = finishHook{f.store, func(a sqlc.FinishWorkflowRunStepParams) {
		f.store.mu.Lock()
		defer f.store.mu.Unlock()
		for _, steps := range f.store.steps {
			for _, x := range steps {
				if x.ID == a.ID && x.StepName == "C" {
					cDone <- struct{}{}
				}
			}
		}
	}}
	top := wf(flowSpec{names: []string{"Split", "Each"}, links: []string{"Split:*>Each"}})
	body := wf(flowSpec{names: []string{"A", "B", "C", "J"}, kinds: map[string]string{"J": kindJoin}, links: []string{"A:*>B", "A:*>C", "B:*>J", "C:*>J"}})
	markYield(&body, "B", "C")
	withBody(&top, "Each", body, "steps.split.output.ids", 1)
	id := f.insertSnap(top, nil, RunPending)
	f.run(id)
	if r := f.status(id); r.Status != RunFinished {
		t.Fatalf("run is %s: %s", r.Status, r.Error)
	}
	for _, c := range f.itemsOf(id) {
		f.store.mu.Lock()
		seq := map[string]int32{}
		for _, x := range f.store.steps[c.ID] {
			seq[x.StepName] = x.Seq
		}
		f.store.mu.Unlock()
		if seq["B"] >= seq["C"] {
			t.Fatalf("item %d: B has seq %d, C %d; want B first", c.ItemIndex.Int32, seq["B"], seq["C"])
		}
	}
	eq(t, yieldTrail(f.eachOutput(id, 1).Output.Yields), []string{"0:b:Any", "0:c:Any", "1:b:Any", "1:c:Any"})
	// C finished first in each item.
	for _, c := range f.itemsOf(id) {
		f.store.mu.Lock()
		var bEnd, cEnd time.Time
		for _, x := range f.store.steps[c.ID] {
			switch x.StepName {
			case "B":
				bEnd = x.FinishedAt.Time
			case "C":
				cEnd = x.FinishedAt.Time
			}
		}
		f.store.mu.Unlock()
		if !cEnd.Before(bEnd) {
			t.Fatalf("item %d: C finished at %v, B at %v; want C first", c.ItemIndex.Int32, cEnd, bEnd)
		}
	}
}

// finishHook is the in-memory engine store with a call after each execution
// is stored finished (IMM-3240), so a test can order steps without a sleep.
type finishHook struct {
	*memEngineStore
	after func(sqlc.FinishWorkflowRunStepParams)
}

func (h finishHook) FinishWorkflowRunStep(ctx context.Context, a sqlc.FinishWorkflowRunStepParams) (int64, error) {
	n, err := h.memEngineStore.FinishWorkflowRunStep(ctx, a)
	if err == nil && n == 1 {
		h.after(a)
	}
	return n, err
}

// forEachBodyOutput on its own: entries that fit keep their outputs, entries
// that fit only without them are truncated, and entries over the cap even then
// give a reason and no output.
func TestForEachBodyOutputCap(t *testing.T) {
	t.Parallel()
	e := &WorkflowEngine{q: newMemEngineStore()}
	ctx := context.Background()
	items := []forEachItem{{Index: 0, Status: itemFinished}}
	entries := func(n int, output string) []forEachYield {
		out := make([]forEachYield, n)
		for i := range out {
			out[i] = forEachYield{ItemIndex: 0, Step: "step", Answer: "Ok", Output: json.RawMessage(output)}
		}
		return out
	}
	if out, reason := forEachBodyOutput(e, ctx, items, entries(2, `{"a":1}`)); reason != "" || strings.Contains(string(out), "truncated") || !strings.Contains(string(out), `"output":{"a":1}`) {
		t.Fatalf("small: %s %q", out, reason)
	}
	big := `{"text":"` + strings.Repeat("x", 40000) + `"}`
	if out, reason := forEachBodyOutput(e, ctx, items, entries(2, big)); reason != "" || !strings.Contains(string(out), `"truncated":true`) || strings.Contains(string(out), "xxx") {
		t.Fatalf("truncated: %.200s %q", out, reason)
	}
	if out, reason := forEachBodyOutput(e, ctx, items, entries(2000, `{}`)); out != nil || !strings.Contains(reason, "its 2000 yields take") {
		t.Fatalf("over: %d bytes, %q", len(out), reason)
	}
}
