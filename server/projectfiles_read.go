package server

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// Project files, read side (IMM-2426). The routes list a project's folder
// and stream a file from the files broker (files/brokerclient, docs/files-broker.md).
// Authorization is the route's permission, ProjectFiles: Read in the
// project, checked by the guard before the handler runs (a Contributor
// holds it, so does everyone who inherits Contributor, and a project token
// of such a role for its own project). The handlers never see another
// project's id, so the broker request is always for the project the guard
// resolved.

// ProjectFileReader is what the read routes need of the files broker; the
// brokerclient.Client is one. nil (the broker is not configured) makes every
// route answer 503.
type ProjectFileReader interface {
	List(ctx context.Context, project, path string) (*broker.ListResponse, error)
	Content(ctx context.Context, project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error)
	Download(ctx context.Context, project, path string, opt brokerclient.ReadOptions) (*brokerclient.Content, error)
}

var _ ProjectFileReader = (*brokerclient.Client)(nil)

// ProjectFilesAPI serves the project files read routes.
type ProjectFilesAPI struct {
	reader ProjectFileReader
	zipper ProjectFileZipper
	log    *zap.Logger

	// Stream timings (projectfiles_stream.go); zero means the default.
	streamPoll, streamHeartbeat, streamLifetime time.Duration
	// streams caps the live listings one user holds open; streamReauth re-checks their access (NewFilesStreamReauth).
	streams         *eventBroker
	streamsPerActor int
	streamReauth    http.Handler

	// The view route (projectfiles_view.go): the token key, the permission
	// re-check, and a clock for tests. All unset means view answers 503.
	viewKey    []byte
	viewAccess ViewAccess
	viewNow    func() time.Time

	// The thumbnail route (projectfiles_thumb.go): its cache and its decode
	// slots, made on first use; a test may set thumbCache first.
	thumbOnce  sync.Once
	thumbCache *thumbCache
	thumbSem   chan struct{}
	// thumbQueued counts requests waiting for or holding a slot.
	thumbQueued atomic.Int32
	// thumbWait is thumbTimeout when zero (a test sets it).
	thumbWait time.Duration
	// thumbEncode is encodeThumb when nil (a test replaces it).
	thumbEncode func(data []byte, w int) ([]byte, string, error)
}

// NewProjectFilesAPI returns the handlers. reader may be nil.
func NewProjectFilesAPI(reader ProjectFileReader, log *zap.Logger) *ProjectFilesAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &ProjectFilesAPI{reader: reader, log: log, streams: newEventBroker()}
}

// ListProjectFilesInput is the request of GET .../files.
type ListProjectFilesInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Path      string `query:"path" required:"false" doc:"A directory relative to the project's folder, with no leading or trailing slash; empty is the root."`
}

// ListProjectFilesOutput is the response of GET .../files.
type ListProjectFilesOutput struct {
	Body struct {
		Path      string             `json:"path" doc:"The directory listed, as asked."`
		Entries   []ProjectFileEntry `json:"entries" nullable:"false" doc:"The entries sorted by name (bytewise); media_type is not set in a listing. Empty for a project whose folder is not provisioned yet."`
		Truncated bool               `json:"truncated" doc:"True when the directory held more entries than the broker returns (5000 by default). The listing is then the first entries the filesystem returned, sorted, not a name prefix, and there is no way to page: narrow by directory."`
	}
}

// FileContentInput is the request of GET .../files/content and .../files/download.
type FileContentInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Path      string `query:"path" doc:"The file, relative to the project's folder, with no leading or trailing slash."`
	Range     string `header:"Range" required:"false" doc:"A single byte range, forwarded to the file: the answer is 206 with Content-Range, or 416 when it is outside the file. A Range of several ranges is ignored and the whole file answered 200."`
	IfRange   string `header:"If-Range" required:"false" doc:"An HTTP date (the Last-Modified of an earlier answer): the range is honoured only while the file has not changed since, else the whole file is sent."`
}

// readerOrUnavailable is the reader, or the 503 every route answers while
// the broker is not configured.
func (a *ProjectFilesAPI) readerOrUnavailable() (ProjectFileReader, error) {
	if a == nil || a.reader == nil {
		return nil, huma.Error503ServiceUnavailable("project files are not available on this server")
	}
	return a.reader, nil
}

// ListFiles is GET /api/v1/projects/{projectID}/files: the entries of one
// directory. A broker 404 for the root means the project's folder is not
// provisioned yet (docs/files-broker.md), which is an empty project and not
// an error; below the root it is a real 404.
func (a *ProjectFilesAPI) ListFiles(ctx context.Context, in *ListProjectFilesInput) (*ListProjectFilesOutput, error) {
	r, err := a.readerOrUnavailable()
	if err != nil {
		return nil, err
	}
	resp, err := r.List(ctx, in.ProjectID, in.Path)
	out := &ListProjectFilesOutput{}
	out.Body.Path = in.Path
	out.Body.Entries = []ProjectFileEntry{}
	if err != nil {
		if in.Path == "" && errors.Is(err, brokerclient.ErrNotFound) {
			return out, nil
		}
		return nil, a.brokerError(ctx, "list project files", err)
	}
	out.Body.Truncated = resp.Truncated
	for _, e := range resp.Entries {
		out.Body.Entries = append(out.Body.Entries, projectFileEntry(&e))
	}
	return out, nil
}

// ViewFile is GET .../files/content: the file's bytes, inline only when its
// type is on inlineMediaTypes and as an attachment otherwise.
func (a *ProjectFilesAPI) ViewFile(ctx context.Context, in *FileContentInput) (*huma.StreamResponse, error) {
	return a.serveFile(ctx, in, false)
}

// DownloadFile is GET .../files/download: always an attachment.
func (a *ProjectFilesAPI) DownloadFile(ctx context.Context, in *FileContentInput) (*huma.StreamResponse, error) {
	return a.serveFile(ctx, in, true)
}

// inlineMediaTypes are the types a view answers inline: images a browser
// draws without running anything, and PDF. SVG and HTML are deliberately
// absent (they run script), as is every other type; those are attachments.
var inlineMediaTypes = map[string]bool{
	"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true, "image/avif": true,
	"application/pdf": true,
}

// The CSP of every file response. default-src 'none' stops a file that is
// rendered anyway from loading or running anything; sandbox makes it an
// opaque origin; frame-ancestors lets only the app itself embed it. A PDF
// gets no sandbox, since Chrome refuses to draw a sandboxed PDF.
const (
	fileCSP    = "default-src 'none'; sandbox; frame-ancestors 'self'"
	fileCSPPDF = "default-src 'none'; frame-ancestors 'self'"
)

func (a *ProjectFilesAPI) serveFile(ctx context.Context, in *FileContentInput, forceDownload bool) (*huma.StreamResponse, error) {
	f, err := a.openFile(ctx, in.ProjectID, in.Path, in.Range, in.IfRange, forceDownload)
	if err != nil {
		return nil, err
	}
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		a.streamFile(ctx, f, hctx.SetHeader, hctx.SetStatus, hctx.BodyWriter())
	}}, nil
}

// openedFile is a file the broker has started to answer, with the decision
// about how to present it. It is shared by the API route (serveFile) and the
// /files link (ServeLink), so both send byte-identical headers.
type openedFile struct {
	c         *brokerclient.Content
	path      string
	mediaType string
	inline    bool
}

// openFile asks the broker for a file and decides whether it is shown inline.
// project is the id the guard resolved. The caller must stream the result
// (streamFile), which closes the body.
func (a *ProjectFilesAPI) openFile(ctx context.Context, project, p, rangeHeader, ifRange string, forceDownload bool) (*openedFile, error) {
	r, err := a.readerOrUnavailable()
	if err != nil {
		return nil, err
	}
	if p == "" {
		return nil, huma.Error400BadRequest("path must name a file")
	}
	opt := brokerclient.ReadOptions{Range: rangeHeader, IfRange: ifRange}
	if strings.Contains(rangeHeader, ",") {
		// More than one range would come back as multipart/byteranges, and
		// this route labels its body with a single type. Answer the whole
		// file instead (200), which RFC 9110 allows a server to do with any
		// Range it does not want to honour. If-Range goes with it.
		opt = brokerclient.ReadOptions{}
	}
	read := r.Content
	if forceDownload {
		read = r.Download
	}
	c, err := read(ctx, project, p, opt)
	if err != nil {
		return nil, a.brokerError(ctx, "read project file", err)
	}
	mediaType, _, _ := mime.ParseMediaType(c.MediaType)
	return &openedFile{c: c, path: p, mediaType: mediaType, inline: !forceDownload && inlineMediaTypes[mediaType]}, nil
}

// streamFile writes the headers, the status and the body of f, and closes it.
func (a *ProjectFilesAPI) streamFile(ctx context.Context, f *openedFile, h func(k, v string), setStatus func(int), w io.Writer) {
	defer f.c.Body.Close()
	h("X-Content-Type-Options", "nosniff")
	h("Cache-Control", "private, no-cache")
	if f.inline && f.mediaType == "application/pdf" {
		h("Content-Security-Policy", fileCSPPDF)
	} else {
		h("Content-Security-Policy", fileCSP)
	}
	if f.inline {
		h("Content-Type", f.mediaType)
		h("Content-Disposition", "inline")
	} else {
		h("Content-Type", "application/octet-stream")
		h("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": safeFilename(f.path)}))
	}
	for _, k := range []string{"Accept-Ranges", "Content-Range", "Last-Modified"} {
		if v := f.c.Header.Get(k); v != "" {
			h(k, v)
		}
	}
	if f.c.Size >= 0 {
		h("Content-Length", strconv.FormatInt(f.c.Size, 10))
	}
	setStatus(f.c.Status)
	if _, err := io.Copy(w, f.c.Body); err != nil {
		// The status is already sent; the client sees a short body. A
		// client that went away is not worth a line.
		if ctx.Err() == nil {
			a.log.Warn("stream project file failed", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		}
	}
}

// safeFilename is the last segment of p with control characters and path
// separators dropped, for Content-Disposition (mime.FormatMediaType encodes
// non-ASCII as RFC 2231). Never empty.
func safeFilename(p string) string {
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '"' {
			return -1
		}
		return r
	}, path.Base(p))
	if name == "" || name == "." {
		return "download"
	}
	return name
}

// brokerError is the API's answer to a files broker failure. Every kind has
// a deliberate status; the broker's own text is logged and never shown.
//
//	400 ErrBadRequest           -> 400 (a path the broker refuses)
//	404 ErrNotFound             -> 404 (also an escape or unreadable entry)
//	409 ErrConflict             -> 409
//	416 ErrRangeNotSatisfiable  -> 416
//	422 ErrUnprocessable        -> 422 (not a directory, not a regular file)
//	503 ErrBusy, ErrUnavailable -> 503 (try again)
//	408 ErrTimeout              -> 504
//	401, 403, 413, 500, other   -> 502: the broker or our config is at fault
//
// A request the client abandoned is answered 503 too; nobody reads it.
func (a *ProjectFilesAPI) brokerError(ctx context.Context, what string, err error) error {
	if ctx.Err() != nil {
		return huma.Error503ServiceUnavailable("the request was cancelled")
	}
	switch {
	case errors.Is(err, brokerclient.ErrBadRequest):
		return huma.Error400BadRequest("the path is not valid")
	case errors.Is(err, brokerclient.ErrNotFound):
		return huma.Error404NotFound("no such file or directory")
	case errors.Is(err, brokerclient.ErrConflict):
		return huma.Error409Conflict("the file is in conflict with its folder")
	case errors.Is(err, brokerclient.ErrRangeNotSatisfiable):
		return huma.NewError(http.StatusRequestedRangeNotSatisfiable, "the range is outside the file")
	case errors.Is(err, brokerclient.ErrUnprocessable):
		return huma.Error422UnprocessableEntity("the entry is not the kind of thing this route reads")
	case errors.Is(err, brokerclient.ErrBusy), errors.Is(err, brokerclient.ErrUnavailable):
		a.log.Warn(what+": files broker busy or unreachable", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return huma.Error503ServiceUnavailable("project files are busy or unreachable; try again")
	case errors.Is(err, brokerclient.ErrTimeout):
		a.log.Warn(what+": files broker timed out", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
		return huma.Error504GatewayTimeout("the files service timed out")
	}
	a.log.Error(what+": files broker fault", zap.String("request_id", RequestIDFromContext(ctx)), zap.Error(err))
	return huma.Error502BadGateway("the files service failed")
}
