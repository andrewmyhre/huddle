package server

import (
	"context"

	coreserver "github.com/andrewmyhre/go-web-base/core/server"
	"github.com/andrewmyhre/huddle/db"
)

type ctxKey int

const (
	resolvedProjectKey ctxKey = iota
	authScopeKey
	resolvedOrganizationKey
)

// noteAuthScope records the db.Scope the guard authorized a signed-in
// caller in.
func noteAuthScope(ctx context.Context, s db.Scope) context.Context {
	return context.WithValue(ctx, authScopeKey, s)
}

// AuthScopeFromContext is the db.Scope the guard authorized this request
// in: the project the route names, the organization the database says it
// belongs to, and global. A handler that authorizes anything further in
// the same place (db.CanGrant for a role binding, IMM-2184) must use this
// value and never assemble a Scope from request input, which could pair a
// project with an organization it is not in. It is set only for a
// signed-in caller who passed a role permission; ok is false otherwise
// (Public and Authenticated routes, project tokens).
func AuthScopeFromContext(ctx context.Context) (db.Scope, bool) {
	s, ok := ctx.Value(authScopeKey).(db.Scope)
	return s, ok
}

// noteResolvedProject records the canonical id of the project the route's
// {projectID} named, as the guard resolved it.
func noteResolvedProject(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, resolvedProjectKey, id)
}

// resolvedProject is the id noteResolvedProject recorded.
func resolvedProject(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(resolvedProjectKey).(string)
	return id, ok
}

// noteResolvedOrganization records the canonical id of the organization the
// route's {orgID} named, as the guard resolved it.
func noteResolvedOrganization(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, resolvedOrganizationKey, id)
}

// resolvedOrganization is the id noteResolvedOrganization recorded.
func resolvedOrganization(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(resolvedOrganizationKey).(string)
	return id, ok
}

// PermissionFromContext returns the declared permission of the route
// handling the request. ok is false outside a route.
var PermissionFromContext = coreserver.PermissionFromContext

// RequestIDFromContext returns the id core's access log generated for the
// in-flight request, or "" outside one.
var RequestIDFromContext = coreserver.RequestIDFromContext

// RequestIDHeader carries the request id back to the caller.
const RequestIDHeader = coreserver.RequestIDHeader

// SessionFromContext returns the session of the request, if a signed-in
// user's cookie was presented and resolved. A request that carried an
// Authorization header has none: it is authenticated by that header alone
// (token.go), so a cookie core's session middleware resolved for it is
// ignored here, and every handler and the guard agree on who the caller is.
func SessionFromContext(ctx context.Context) (*Session, bool) {
	// A personal token (IMM-2871) is its user: the guard decides what it may
	// call (personalGate), then every handler and the authorizer see the user.
	if pt, ok := PersonalTokenFromContext(ctx); ok {
		return &Session{UserID: pt.User}, true
	}
	if bearerPresented(ctx) {
		return nil, false
	}
	return coreserver.SessionFromContext(ctx)
}

// ownOnlyKey marks a request that passed the guard only through its
// permission's Own variant (ReadOwn, CreateOwn): the handler limits it to
// sessions the caller created.
type ownOnlyKey struct{}

func noteOwnOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, ownOnlyKey{}, true)
}

// OwnOnly reports whether the request may reach only what its caller
// created (see guard.check).
func OwnOnly(ctx context.Context) bool {
	v, _ := ctx.Value(ownOnlyKey{}).(bool)
	return v
}
