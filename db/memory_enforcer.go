package db

import (
	"fmt"

	"github.com/casbin/casbin/v2"
	"github.com/casbin/casbin/v2/model"
)

// memoryModelString is a copy of core's RBAC-with-domains model. The domain (r.dom) scopes
// a role binding to one project or to the global domain. It is deliberately
// not required to equal the domain of the role definition (p.dom), which is
// always Global: the binding's domain is where the user draws their
// permissions from, so scoping is enforced by the binding, and the authorizer
// also checks the global domain so a wildcard binding applies everywhere.
// Because p.dom is not matched, core's NewEnforcer removes every p rule that is not
// a role definition from the code below, so no stray rule can apply.
const memoryModelString = `
[request_definition]
r = sub, dom, obj, act

[policy_definition]
p = sub, obj, act, dom

[role_definition]
g = _, _, _

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = g(r.sub, p.sub, r.dom) && r.obj == p.obj && r.act == p.act
`

// NewMemoryEnforcer is NewEnforcer with no storage and no admin: the same
// model and role definitions, held in memory only, so a binding added to it
// is lost with it. It is for tests that need the real policy without
// Postgres.
//
// Core builds its enforcer only over a pool and keeps its model private, so
// this holds a copy of it (memoryModelString). TestMemoryModelMatchesCore
// compares the copy with the model of an enforcer built by core.
func NewMemoryEnforcer() (*Enforcer, error) {
	m, err := model.NewModelFromString(memoryModelString)
	if err != nil {
		return nil, fmt.Errorf("build rbac model: %w", err)
	}
	ce, err := casbin.NewEnforcer(m)
	if err != nil {
		return nil, fmt.Errorf("new casbin enforcer: %w", err)
	}
	e := WrapEnforcer(ce)
	for _, rule := range wantedPolicies() {
		if _, err := e.AddPolicy(rule); err != nil {
			return nil, fmt.Errorf("load role definitions: add %v: %w", rule, err)
		}
	}
	return e, nil
}

// wantedPolicies is every role's flattened permissions as p rules, all in
// the global domain.
func wantedPolicies() [][]string {
	var out [][]string
	for _, r := range roles {
		for _, p := range flatten(r.name) {
			out = append(out, []string{r.name, p.resource, p.action, Global})
		}
	}
	return out
}
