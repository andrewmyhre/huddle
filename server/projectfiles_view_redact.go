package server

import (
	"context"
	"net/http"
	"strings"
)

// A view token is a credential, and the epic says none is logged (IMM-2684).
// Core's access log writes r.URL.Path after the request is served, from the
// request it created before any middleware ran. The *url.URL of a request
// is shared with the copies WithContext makes, so a middleware that rewrites
// the path in place changes what that log line shows. viewTokenRedaction
// moves the token of a /view/ request into the context and replaces it in
// the path with viewRedacted, before routing, so the log (and anything else
// that reads the URL later) sees /view/-/docs/index.html. The ingress's own
// access log is outside the API and still sees the whole URL.

// viewRedacted stands in for the token in the request path.
const viewRedacted = "-"

type viewTokenCtxKey struct{}

// splitViewPath cuts "/view/{token}/rest" into the token and the path with
// the token replaced by viewRedacted. ok is false for any other path. The
// token is the segment after /view/: base64url and a dot never need an escape,
// so the same cut works on the raw and the decoded form.
func splitViewPath(p string) (token, redacted string, ok bool) {
	rest, found := strings.CutPrefix(p, ViewPrefix+"/")
	if !found {
		return "", "", false
	}
	token, tail, hasTail := strings.Cut(rest, "/")
	if token == "" || token == viewRedacted {
		return "", "", false
	}
	redacted = ViewPrefix + "/" + viewRedacted
	if hasTail {
		redacted += "/" + tail
	}
	return token, redacted, true
}

// viewTokenRedaction is the middleware. The handler reads the token with
// viewTokenOf, never from the path.
func viewTokenRedaction() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Every response under /view, including the router's own 404 and
			// 405, carries the sandbox headers.
			if r.URL.Path == ViewPrefix || strings.HasPrefix(r.URL.Path, ViewPrefix+"/") {
				viewHeaders(w.Header())
			}
			token, redacted, ok := splitViewPath(r.URL.Path)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			if _, raw, ok := splitViewPath(r.URL.RawPath); ok {
				r.URL.RawPath = raw
			}
			r.URL.Path = redacted
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), viewTokenCtxKey{}, token)))
		})
	}
}

func viewTokenOf(ctx context.Context) string {
	t, _ := ctx.Value(viewTokenCtxKey{}).(string)
	return t
}
