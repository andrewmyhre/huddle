package main

import (
	"testing"

	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
)

// TestIntegrationKindsRegistry builds the registry the way wiring.go does, so
// a kind whose level schema does not compile, a requirement on an unregistered
// kind or a requires cycle fails here and not as an api that exits at startup.
func TestIntegrationKindsRegistry(t *testing.T) {
	reg, err := newIntegrationKinds(intvolumes.New(nil, nil, nil))
	if err != nil {
		t.Fatalf("the production integration registry is invalid: %v", err)
	}
	for _, kind := range reg.Kinds() {
		i, err := reg.Get(kind)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range i.Levels() {
			if _, ok := reg.Schema(kind, l); !ok {
				t.Errorf("%s lists level %s but holds no compiled schema", kind, l)
			}
		}
	}
}
