// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"testing"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// labKindPending are AgentEvent kinds labEventKind does not name yet, so
// they are stored as "unknown". The UI's display filter always shows an
// unknown kind, and every permission event. None are pending: IMM-2011
// named permission_requested and permission_resolved.
var labKindPending = map[string]bool{}

// Every AgentEvent kind is stored under its own proto field name, read from
// the descriptor rather than typed here. A kind added to the proto without
// a case in labEventKind fails this test instead of being stored as
// "unknown" and slipping past the UI's display filter (IMM-2013,
// docs/user-settings.md). The UI's displayFilter test checks the same names,
// read from the .proto file, against its mapping.
func TestLabEventKindIsTheProtoFieldName(t *testing.T) {
	t.Parallel()
	kinds := (&harnessv1.AgentEvent{}).ProtoReflect().Descriptor().Oneofs().ByName("kind").Fields()
	if kinds.Len() < 18 {
		t.Fatalf("AgentEvent.kind has %d fields, want at least 18", kinds.Len())
	}
	for i := 0; i < kinds.Len(); i++ {
		f := kinds.Get(i)
		ev := &harnessv1.AgentEvent{AgentId: "main", Seq: 1}
		m := ev.ProtoReflect()
		m.Set(f, protoreflect.ValueOfMessage(m.NewField(f).Message()))
		got := labEventKind(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}})
		want := string(f.Name())
		if labKindPending[want] {
			want = "unknown"
		}
		if got != want {
			t.Errorf("labEventKind(%s) = %q, want %q", f.Name(), got, want)
		}
	}
}
