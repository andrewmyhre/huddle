// Package mcpclient is a server-side client for remote MCP servers
// (IMM-2675, epic IMM-2672). It speaks the current Streamable HTTP transport
// and the legacy HTTP+SSE one, and covers tools only: initialize, tools/list
// (following pagination) and tools/call. Resources, prompts and sampling are
// not implemented, and a server request for sampling is ignored.
//
// The API holds each server's credential and calls the remote server on the
// harness's behalf, so a pod never holds a token. The credential comes from a
// Credentials value the caller supplies per call; on a 401 the client asks it
// for a forced refresh and retries once, and a second 401 is ErrNeedsAuth.
//
// Every dialled address is checked against Options.CheckAddr at connect time,
// on the address actually being connected to, so a name that resolves to a
// private address at call time (DNS rebinding) is refused even though the URL
// passed validation when it was saved. Redirects are never followed.
//
// Sessions are cached per (project, server) and closed after an idle period.
// Results are returned as the remote server's own JSON, verbatim.
package mcpclient
