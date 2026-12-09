package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/files/broker"
)

// Core v0.5.0's Operation has neither DefaultStatus nor Parameters, so the
// OpenAPI document it renders lacks two things huddle-go's contract has:
// the success status of a create (201, 202) and the Huddle-Organization
// header on every project route. The wire is unaffected (Register sets the
// status at runtime, and the guard reads the header), only the document, so
// specPatch puts both back into the served document and ui/openapi.json
// stays what it was. It is core Middleware that sits in front of the spec
// route and rewrites its answer. Delete it when core grows both fields.

// specPatch rewrites the body GET specPath answers.
func specPatch(specPath string, log *zap.Logger) func(http.Handler) http.Handler {
	var (
		once    sync.Once
		patched []byte
	)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.Path != specPath {
				next.ServeHTTP(w, r)
				return
			}
			rec := &bufferedResponse{header: http.Header{}, status: http.StatusOK}
			next.ServeHTTP(rec, r)
			if rec.status != http.StatusOK {
				rec.copyTo(w, rec.body.Bytes())
				return
			}
			once.Do(func() {
				out, err := patchSpec(rec.body.Bytes())
				if err != nil {
					// Serve core's document rather than none: the routes
					// themselves are unaffected.
					log.Error("patch the OpenAPI document", zap.Error(err))
					out = rec.body.Bytes()
				}
				patched = out
			})
			rec.copyTo(w, patched)
		})
	}
}

// bufferedResponse holds a handler's answer so it can be rewritten.
type bufferedResponse struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (b *bufferedResponse) Header() http.Header         { return b.header }
func (b *bufferedResponse) WriteHeader(status int)      { b.status = status }
func (b *bufferedResponse) Write(p []byte) (int, error) { return b.body.Write(p) }

func (b *bufferedResponse) copyTo(w http.ResponseWriter, body []byte) {
	for k, v := range b.header {
		w.Header()[k] = v
	}
	w.Header().Del("Content-Length")
	w.WriteHeader(b.status)
	_, _ = w.Write(body)
}

// organizationHeaderParam documents the Huddle-Organization header on every
// operation whose path names a project, where it chooses the organization a
// project slug is resolved in. The guard reads it for every request
// (routeRef); it is documentation only, and Huma does not validate it.
func organizationHeaderParam() map[string]any {
	return map[string]any{
		"name":        OrganizationHeader,
		"in":          "header",
		"description": "The organization a project slug in the path is resolved in, by id or slug. Without it, a project token's own organization, else the signed-in caller's only one (400 when there is more than one). A project id works without it; an id outside the named organization is not found. A project token should not send it.",
		"schema":      map[string]any{"type": "string"},
	}
}

// patchSpec restores the two things above in the document core rendered.
// It edits the document as generic JSON (numbers kept as written), because
// huma.OpenAPI cannot be decoded back from its own output. Huma writes
// object keys in sorted order and so does encoding/json for a map, so a
// document nothing is restored in comes out byte for byte as it went in
// (TestPatchSpecChangesNothingElse).
func patchSpec(doc []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.UseNumber()
	var api map[string]any
	if err := dec.Decode(&api); err != nil {
		return nil, err
	}
	paths, _ := api["paths"].(map[string]any)
	for path, item := range paths {
		methods, _ := item.(map[string]any)
		for _, v := range methods {
			op, ok := v.(map[string]any)
			if !ok {
				continue
			}
			id, _ := op["operationId"].(string)
			if st, ok := operationStatuses.Load(id); ok {
				restoreStatus(op, st.(int))
			}
			if _, ok := operationStreams.Load(id); ok {
				restoreEventStream(op)
			}
			if _, ok := operationDeprecated.Load(id); ok {
				op["deprecated"] = true
			}
			if _, ok := operationFiles.Load(id); ok {
				restoreFileBody(op)
			}
			if strings.HasPrefix(id, "download-") && strings.HasSuffix(id, "-skill") {
				restoreZipDownload(op)
			}
			if id == "export-workflow" {
				restoreYAMLDownload(op)
			}
			if strings.Contains(path, "{"+ProjectIDParam+"}") {
				params, _ := op["parameters"].([]any)
				op["parameters"] = append([]any{organizationHeaderParam()}, params...)
			}
		}
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(true)
	if err := enc.Encode(api); err != nil {
		return nil, err
	}
	return bytes.TrimRight(out.Bytes(), "\n"), nil
}

// restoreStatus moves op's success response from 200, where core's
// Register left it, to status.
func restoreStatus(op map[string]any, status int) {
	responses, _ := op["responses"].(map[string]any)
	ok, found := responses["200"].(map[string]any)
	if !found {
		return
	}
	delete(responses, "200")
	ok["description"] = http.StatusText(status)
	responses[strconv.Itoa(status)] = ok
}

// restoreEventStream documents the 200 of a streamed route as
// text/event-stream, a stream of text.
func restoreEventStream(op map[string]any) {
	responses, _ := op["responses"].(map[string]any)
	ok, found := responses["200"].(map[string]any)
	if !found {
		return
	}
	ok["description"] = "The event stream."
	ok["content"] = map[string]any{"text/event-stream": map[string]any{"schema": map[string]any{"type": "string"}}}
}

// restoreZipDownload documents the 200 of a skill bundle download as
// application/zip (IMM-2877): Huma describes a []byte body as base64 JSON.
func restoreZipDownload(op map[string]any) {
	responses, _ := op["responses"].(map[string]any)
	ok, found := responses["200"].(map[string]any)
	if !found {
		return
	}
	ok["description"] = "The skill's bundle, a zip."
	ok["content"] = map[string]any{"application/zip": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}}}
}

// restoreYAMLDownload documents the 200 of the workflow export as
// application/yaml (IMM-3082), as restoreZipDownload does for a skill.
func restoreYAMLDownload(op map[string]any) {
	responses, _ := op["responses"].(map[string]any)
	ok, found := responses["200"].(map[string]any)
	if !found {
		return
	}
	ok["description"] = "The workflow as a version 1 YAML file."
	ok["content"] = map[string]any{"application/yaml": map[string]any{"schema": map[string]any{"type": "string"}}}
}

// restoreFileBody documents a file upload route: the request body is the
// file (Huma was given none, so as not to buffer it), and a 201 or a 200
// answers with the stored entry. The success response Huma wrote for the
// stream is replaced.
func restoreFileBody(op map[string]any) {
	op["requestBody"] = map[string]any{
		"required": true,
		"content": map[string]any{"application/octet-stream": map[string]any{
			"schema": map[string]any{"type": "string", "format": "binary"},
		}},
		"description": "The file's bytes, at most " + strconv.FormatInt(broker.MaxFileBytes, 10) + ". Streamed to the files broker, never held by the API; a Content-Length over the cap is refused with 413 before a byte is read.",
	}
	responses, _ := op["responses"].(map[string]any)
	if responses == nil {
		return
	}
	delete(responses, "200")
	entry := map[string]any{"content": map[string]any{"application/json": map[string]any{"schema": projectFileEntrySchema()}}}
	created := map[string]any{"description": "Created: no file was at the path."}
	replaced := map[string]any{"description": "OK: a file was replaced."}
	for k, v := range entry {
		created[k], replaced[k] = v, v
	}
	responses["201"] = created
	responses["200"] = replaced
}

// projectFileEntrySchema is ProjectFileEntry's JSON schema, written out because
// Huma, given a stream, registers none.
func projectFileEntrySchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"name":       map[string]any{"type": "string"},
			"kind":       map[string]any{"type": "string", "enum": []any{"file", "dir", "symlink", "other"}},
			"size":       map[string]any{"type": "integer", "format": "int64"},
			"mod_time":   map[string]any{"type": "string", "format": "date-time"},
			"media_type": map[string]any{"type": "string"},
			"sha256":     map[string]any{"type": "string", "description": "Lowercase hex of the stored content."},
		},
		"required":             []any{"name", "kind", "size", "mod_time"},
		"additionalProperties": false,
	}
}
