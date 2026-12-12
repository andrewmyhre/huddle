package server

import (
	"net/http"
	"strings"
	"testing"
)

// replace_body on a step PATCH (IMM-3239): a for-each's body turned into a call
// in one write, over the in-memory store. The SQL (the cascade, the lock) is
// workflow_body_replace_db_test.go's.

func TestWorkflowStepReplaceBody(t *testing.T) {
	rig := newStepRig(t)
	top := rig.add(rig.flowA, map[string]any{"name": "Top"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	a := rig.add(rig.flowA, map[string]any{"name": "A", "parent_step_id": each.ID, "yield": true})
	b := rig.add(rig.flowA, map[string]any{"name": "B", "parent_step_id": each.ID})
	inner := rig.add(rig.flowA, map[string]any{"name": "Inner", "kind": "for_each", "parent_step_id": each.ID})
	deep := rig.add(rig.flowA, map[string]any{"name": "Deep", "parent_step_id": inner.ID})
	deep2 := rig.add(rig.flowA, map[string]any{"name": "Deep2", "parent_step_id": inner.ID})
	last := rig.add(rig.flowA, map[string]any{"name": "Last"})
	rig.link(rig.flowA, top.ID, "", each.ID)
	rig.link(rig.flowA, each.ID, "", last.ID)
	rig.link(rig.flowA, a.ID, "", b.ID)
	rig.link(rig.flowA, b.ID, "", "")
	rig.link(rig.flowA, deep.ID, "", deep2.ID)

	callee := uuidString(rig.flowA2)
	body := []string{a.ID, b.ID, inner.ID}
	// Without the flag the refusal stays, and nothing changes.
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"call_workflow_id": callee}), http.StatusUnprocessableEntity, "has body steps")
	// The flag needs a callee, and a for-each.
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true}), http.StatusUnprocessableEntity, "replace_body needs call_workflow_id")
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": nil}), http.StatusUnprocessableEntity, "replace_body needs call_workflow_id")
	rig.wantDetail(rig.patch(rig.flowA, top.ID, map[string]any{"replace_body": true, "call_workflow_id": callee}), http.StatusUnprocessableEntity, "only a for_each has a body")
	// expect_body is required, and must be ids.
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": callee}), http.StatusUnprocessableEntity, "replace_body needs expect_body")
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": callee, "expect_body": []string{"x"}}), http.StatusUnprocessableEntity, "expect_body must be a list of step ids")
	// A stale body (a step missing, one extra, or a nested step listed) is 409.
	for _, stale := range [][]string{{a.ID, b.ID}, {a.ID, b.ID, inner.ID, top.ID}, {a.ID, b.ID, inner.ID, deep.ID}, {}} {
		rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": callee, "expect_body": stale}), http.StatusConflict, "body changed since you loaded it")
	}
	// A refused change keeps the body: a place outside the list without it.
	rig.wantDetail(rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": callee, "expect_body": body, "position": 7}), http.StatusUnprocessableEntity, "position")
	if n := rig.names(rig.flowA); n != "Top,Each,A,B,Inner,Deep,Deep2,Last" {
		t.Fatalf("after the refusals = %s, want every step kept", n)
	}
	if n := len(rig.listLinks(rig.flowA).Links); n != 5 {
		t.Fatalf("links after the refusals = %d, want 5", n)
	}

	r := rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": callee, "expect_body": []string{inner.ID, b.ID, a.ID}, "input_map": map[string]string{"issue": "{{item}}"}})
	if r.code != http.StatusOK {
		t.Fatalf("replace_body: %d %s", r.code, r.body)
	}
	if !strings.Contains(r.body, `"call_workflow_id":"`+callee+`"`) || !strings.Contains(r.body, `"issue":"{{item}}"`) {
		t.Errorf("the reply lacks the call: %s", r.body)
	}
	// The body is gone, nested body included, and the positions are dense.
	if n := rig.names(rig.flowA); n != "Top,Each,Last" {
		t.Errorf("after replace_body = %s, want Top,Each,Last", n)
	}
	// The body's links went with it; the top level's stay.
	var got []string
	for _, l := range rig.listLinks(rig.flowA).Links {
		got = append(got, l.FromStepID)
	}
	if len(got) != 2 || strings.Contains(strings.Join(got, " "), a.ID) || strings.Contains(strings.Join(got, " "), deep.ID) {
		t.Errorf("links after replace_body from %v, want Top's and Each's only", got)
	}

	// A retry, with no body left, is the same change and succeeds.
	if r := rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": callee, "expect_body": []string{}, "input_map": map[string]string{"issue": "{{item}}"}}); r.code != http.StatusOK {
		t.Fatalf("a retried replace_body: %d %s", r.code, r.body)
	}
	if n := rig.names(rig.flowA); n != "Top,Each,Last" {
		t.Errorf("after the retry = %s", n)
	}
	// Now a call form, it takes no body step.
	rig.wantDetail(rig.post(rig.flowA, map[string]any{"name": "x", "parent_step_id": each.ID}), http.StatusUnprocessableEntity, "either a called workflow or a body")
}

// A position in the same PATCH is a place in the list without the body.
func TestWorkflowStepReplaceBodyWithPosition(t *testing.T) {
	rig := newStepRig(t)
	rig.add(rig.flowA, map[string]any{"name": "Top"})
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	a := rig.add(rig.flowA, map[string]any{"name": "A", "parent_step_id": each.ID})
	b := rig.add(rig.flowA, map[string]any{"name": "B", "parent_step_id": each.ID})
	rig.add(rig.flowA, map[string]any{"name": "Last"})
	if r := rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": uuidString(rig.flowA2), "expect_body": []string{a.ID, b.ID}, "position": 2}); r.code != http.StatusOK {
		t.Fatalf("replace_body with a position: %d %s", r.code, r.body)
	}
	if n := rig.names(rig.flowA); n != "Top,Last,Each" {
		t.Errorf("after replace_body to place 2 = %s, want Top,Last,Each", n)
	}
}

// A body step that promoted a variable (IMM-3233) goes with the body: a
// reader left outside it gets the unknown_variable warning, nothing refuses
// the replace, and the name is free to promote again.
func TestWorkflowStepReplaceBodyDropsAVariable(t *testing.T) {
	rig := newStepRig(t)
	each := rig.add(rig.flowA, map[string]any{"name": "Each", "kind": "for_each"})
	find := rig.add(rig.flowA, map[string]any{"name": "Find", "parent_step_id": each.ID, "output_fields": []any{noteField(true)}})
	use := rig.add(rig.flowA, map[string]any{"name": "Use", "parent_step_id": each.ID, "prompt": "use {{note}}"})
	report := rig.add(rig.flowA, map[string]any{"name": "Report", "prompt": "report {{note}}"})
	rig.link(rig.flowA, each.ID, "", report.ID)
	rig.link(rig.flowA, find.ID, "", use.ID)
	unknown := func() []string {
		var on []string
		for _, w := range rig.listLinks(rig.flowA).Validation.Warnings {
			if w.Kind == warnUnknownVariable {
				on = append(on, w.StepID)
			}
		}
		return on
	}
	if on := unknown(); len(on) != 0 {
		t.Fatalf("unknown_variable before the replace on %v, want none", on)
	}
	if r := rig.patch(rig.flowA, each.ID, map[string]any{"replace_body": true, "call_workflow_id": uuidString(rig.flowA2), "expect_body": []string{find.ID, use.ID}}); r.code != http.StatusOK {
		t.Fatalf("replace_body over a promoting step: %d %s", r.code, r.body)
	}
	if on := unknown(); len(on) != 1 || on[0] != report.ID {
		t.Errorf("unknown_variable after the replace on %v, want Report's only", on)
	}
	if r := rig.post(rig.flowA, map[string]any{"name": "Again", "output_fields": []any{noteField(true)}}); r.code != http.StatusCreated && r.code != http.StatusOK {
		t.Errorf("promoting note again after its step went: %d %s", r.code, r.body)
	}
	if on := unknown(); len(on) != 0 {
		t.Errorf("unknown_variable once note is promoted again on %v, want none", on)
	}
}
