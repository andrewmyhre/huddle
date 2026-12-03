package server

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// Project files, zip download (IMM-2428). The files broker owns the
// filesystem and its confinement, so it also builds the archive: it walks the
// named paths under its caps and streams one zip (docs/files-broker.md). The
// API never assembles a zip from many reads and never holds one: the broker's
// body is copied straight to the caller, so memory is one copy buffer
// whatever the size, and the broker bounds how long the stream may hold its
// in-flight slot. Same permission as the read routes, ProjectFiles: Read.

const (
	// ProjectFileZipPath streams one zip of the paths named by repeated
	// ?path= parameters.
	ProjectFileZipPath = ProjectFilesPath + "/zip"
	// ProjectFileZipPreflightPath says what that zip would hold.
	ProjectFileZipPreflightPath = ProjectFileZipPath + "/preflight"
)

// ProjectFileZipper is what the zip routes need of the files broker; the
// brokerclient.Client is one.
type ProjectFileZipper interface {
	Zip(ctx context.Context, project string, paths []string) (*brokerclient.Content, error)
	ZipPreflight(ctx context.Context, project string, paths []string) (*broker.ZipPreflight, error)
}

var _ ProjectFileZipper = (*brokerclient.Client)(nil)

// WithZip gives the API its zipper. Without one (the broker is not
// configured, or cannot zip) the zip routes answer 503.
func (a *ProjectFilesAPI) WithZip(z ProjectFileZipper) *ProjectFilesAPI {
	a.zipper = z
	return a
}

// ZipInput is the request of the zip routes.
type ZipInput struct {
	ProjectID string   `path:"projectID" doc:"The project's id or its slug."`
	Paths     []string `query:"path,explode" doc:"A file or directory, relative to the project's folder, with no leading or trailing slash; repeat the parameter for several (at most 100). A lone dot is the whole project. A directory is included with everything below it."`
}

// ZipPreflightOutput is the response of GET .../files/zip/preflight.
type ZipPreflightOutput struct {
	Body struct {
		Files      int64 `json:"files" doc:"Regular files the zip would hold."`
		Dirs       int64 `json:"dirs" doc:"Directories the zip would hold (an empty one is kept as an empty entry)."`
		Bytes      int64 `json:"bytes" doc:"The files' summed size, uncompressed."`
		Skipped    int64 `json:"skipped" doc:"Left out: symlinks and special files met inside a directory, upload temp files, names that cannot be a safe zip entry name, and directories nested more than 64 deep."`
		MaxBytes   int64 `json:"max_bytes" doc:"The cap on bytes."`
		MaxEntries int64 `json:"max_entries" doc:"The cap on files plus dirs."`
		Exceeded   bool  `json:"exceeded" doc:"True when the selection is over a cap: the zip route refuses it (413). The walk stopped at the first cap it crossed, so files, dirs and bytes are then lower bounds."`
	}
}

// maxZipPaths mirrors broker.MaxZipPaths so a request that is too wide is
// refused before the broker is asked.
const maxZipPaths = broker.MaxZipPaths

func (a *ProjectFilesAPI) zipperOrUnavailable(in *ZipInput) (ProjectFileZipper, error) {
	if a == nil || a.zipper == nil {
		return nil, huma.Error503ServiceUnavailable("project files are not available on this server")
	}
	if n := len(in.Paths); n == 0 || n > maxZipPaths {
		return nil, huma.Error400BadRequest("name between 1 and " + strconv.Itoa(maxZipPaths) + " paths (repeat the path parameter)")
	}
	// A query string cannot tell a lone ?path= from no path at all, so the
	// whole project is spelled "." here; the broker's spelling is "".
	for i, p := range in.Paths {
		if p == "." {
			in.Paths[i] = ""
		}
	}
	return a.zipper, nil
}

// zipError is brokerError plus the zip's own 413: a selection over the
// broker's caps.
func (a *ProjectFilesAPI) zipError(ctx context.Context, what string, err error) error {
	if ctx.Err() == nil && errors.Is(err, brokerclient.ErrTooLarge) {
		return huma.NewError(http.StatusRequestEntityTooLarge, "the selection is over the zip size or entry limit; choose fewer or smaller items (the preflight route says by how much)")
	}
	return a.brokerError(ctx, what, err)
}

// ZipPreflight is GET /api/v1/projects/{projectID}/files/zip/preflight.
func (a *ProjectFilesAPI) ZipPreflight(ctx context.Context, in *ZipInput) (*ZipPreflightOutput, error) {
	z, err := a.zipperOrUnavailable(in)
	if err != nil {
		return nil, err
	}
	pf, err := z.ZipPreflight(ctx, in.ProjectID, in.Paths)
	if err != nil {
		return nil, a.zipError(ctx, "zip preflight", err)
	}
	out := &ZipPreflightOutput{}
	out.Body.Files, out.Body.Dirs, out.Body.Bytes, out.Body.Skipped = pf.Files, pf.Dirs, pf.Bytes, pf.Skipped
	out.Body.MaxBytes, out.Body.MaxEntries, out.Body.Exceeded = pf.MaxBytes, pf.MaxEntries, pf.Exceeded
	return out, nil
}

// Zip is GET /api/v1/projects/{projectID}/files/zip: an attachment, never
// inline. The broker refuses a selection over its caps before the first
// byte, so that is a 413 here; a failure after the headers can only cut the
// stream, and a cut zip must not look finished, so the connection is aborted
// (a chunked body would otherwise end cleanly) and the client's download
// fails.
func (a *ProjectFilesAPI) Zip(ctx context.Context, in *ZipInput) (*huma.StreamResponse, error) {
	z, err := a.zipperOrUnavailable(in)
	if err != nil {
		return nil, err
	}
	c, err := z.Zip(ctx, in.ProjectID, in.Paths)
	if err != nil {
		return nil, a.zipError(ctx, "zip project files", err)
	}
	name := zipFilename(in.Paths)
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		defer c.Body.Close()
		h := hctx.SetHeader
		h("X-Content-Type-Options", "nosniff")
		h("Cache-Control", "private, no-cache")
		h("X-Accel-Buffering", "no") // ingress-nginx must not spool the zip to disk
		h("Content-Security-Policy", fileCSP)
		h("Content-Type", "application/zip")
		h("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		hctx.SetStatus(http.StatusOK)
		if _, err := io.Copy(hctx.BodyWriter(), c.Body); err != nil {
			if ctx.Err() == nil {
				a.log.Warn("stream project zip failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
			}
			panic(http.ErrAbortHandler)
		}
	}}, nil
}

// zipFilename names the download: the one selected item's own name, else
// files.zip (the whole project is files.zip too).
func zipFilename(paths []string) string {
	if len(paths) == 1 && paths[0] != "" {
		return safeFilename(paths[0]) + ".zip"
	}
	return "files.zip"
}
