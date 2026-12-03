package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humachi"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
)

// The project files write routes (IMM-2427): upload, replace, new folder,
// move and delete, each forwarded to the files broker through
// files/brokerclient (docs/files-broker.md). The read routes are another
// file's, so both can be built together.
//
// Who may write is the route's own permission, checked by the guard in the
// project's domain before any handler runs: ProjectFiles: Create for an
// upload of a new file and a new folder, Patch for replacing a file and for
// a move, Delete for a delete. A Contributor holds all four verbs, and no
// project token role holds any, so a token is refused (403) on every route
// here. Nothing here asks for more than the route declares.

const (
	filesWriteBase = ProjectPath + "/files"
	// FilesUploadPath uploads a new file (POST) or replaces one (PUT, a
	// different permission), with the file as the request body. The read
	// routes' content path is the same URL with GET.
	FilesUploadPath = filesWriteBase + "/content"
	// FilesMkdirPath makes a directory.
	FilesMkdirPath = filesWriteBase + "/mkdir"
	// FilesMovePath renames a file or directory within the project.
	FilesMovePath = filesWriteBase + "/move"
	// FilesEntryPath deletes a file or directory.
	FilesEntryPath = filesWriteBase + "/entry"
)

// filesRetryAfter is the Retry-After of a 503 for a busy broker when the
// broker named none.
const filesRetryAfter = time.Second

// FilesWriter is what the write routes need of the files broker; it is
// *brokerclient.Client.
type FilesWriter interface {
	Upload(ctx context.Context, project, path string, body io.Reader, size int64, opt brokerclient.WriteOptions) (*broker.Entry, bool, error)
	Mkdir(ctx context.Context, project, path string, parents bool) (*broker.Entry, error)
	Move(ctx context.Context, project, from, to string, overwrite bool) error
	DeleteEntry(ctx context.Context, project, path string, recursive bool) error
	// Stat is read only to tell a missing project folder from a missing
	// path after a 404 (notFound).
	Stat(ctx context.Context, project, path string) (*broker.Entry, error)
}

var _ FilesWriter = (*brokerclient.Client)(nil)

// FilesWriteAPI serves the project files write routes.
type FilesWriteAPI struct {
	files FilesWriter
	log   *zap.Logger
}

// NewFilesWriteAPI returns the write routes over files. files is nil when
// the broker is not configured (HUDDLE_FILES_BROKER_URL unset): every route
// then answers 503, so a deployment without the broker says so instead of
// failing on a nil client.
func NewFilesWriteAPI(files FilesWriter, log *zap.Logger) *FilesWriteAPI {
	if log == nil {
		log = zap.NewNop()
	}
	return &FilesWriteAPI{files: files, log: log}
}

// ProjectFileEntry is a file or directory: an entry of a listing (the read
// routes, media_type and sha256 unset) and what a write route answers with.
type ProjectFileEntry struct {
	Name      string    `json:"name" doc:"The last path segment."`
	Kind      string    `json:"kind" enum:"file,dir,symlink,other"`
	Size      int64     `json:"size" doc:"Bytes; 0 for a directory."`
	ModTime   time.Time `json:"mod_time"`
	MediaType string    `json:"media_type,omitempty" required:"false" doc:"The detected type of a regular file, when known."`
	SHA256    string    `json:"sha256,omitempty" required:"false" doc:"Lowercase hex of the stored content, on the answer to an upload. Send it back as expected_sha256 to replace the file only if it is unchanged."`
}

func projectFileEntry(e *broker.Entry) ProjectFileEntry {
	if e == nil {
		return ProjectFileEntry{}
	}
	return ProjectFileEntry{Name: e.Name, Kind: string(e.Kind), Size: e.Size, ModTime: e.ModTime, MediaType: e.MediaType, SHA256: e.SHA256}
}

// filesProject is the broker's project id for the route's {projectID}, which
// the guard has already replaced with the canonical lowercase uuid.
func filesProject(id string) (string, error) {
	u, err := parseProjectID(id)
	if err != nil {
		return "", err
	}
	return uuidString(u), nil
}

// ready answers 503 when the broker is not configured.
func (a *FilesWriteAPI) ready() error {
	if a == nil || a.files == nil {
		return huma.Error503ServiceUnavailable("project files are not available: the files broker is not configured on this server")
	}
	return nil
}

// A fileFailure is how a broker failure is answered: a status, a detail and
// an optional Retry-After in seconds.
type fileFailure struct {
	status     int
	detail     string
	retryAfter time.Duration
}

// classifyFileError is the one table from a brokerclient error to this API's
// answer. The broker's own message is shown for the kinds that are about the
// caller's request (it names the caller's own path and flags); a fault on
// the API's or broker's side gets a fixed text and is logged by the caller.
func classifyFileError(err error) fileFailure {
	var be *brokerclient.Error
	msg := ""
	if errors.As(err, &be) {
		msg = be.Message
	}
	with := func(base string) string {
		if msg == "" {
			return base
		}
		return base + ": " + msg
	}
	switch {
	case errors.Is(err, context.Canceled):
		// The caller went away; nobody reads this, but the access log does.
		return fileFailure{status: 499, detail: "the request was cancelled"}
	case errors.Is(err, brokerclient.ErrBadRequest):
		return fileFailure{status: http.StatusBadRequest, detail: with("the path or a flag is not valid")}
	case errors.Is(err, brokerclient.ErrForbidden):
		return fileFailure{status: http.StatusForbidden, detail: with("the entry's permissions in the project's files do not allow this")}
	case errors.Is(err, brokerclient.ErrNotFound):
		return fileFailure{status: http.StatusNotFound, detail: "no such file or directory"}
	case errors.Is(err, brokerclient.ErrTimeout):
		return fileFailure{status: http.StatusRequestTimeout, detail: "the upload stalled or took too long; nothing was stored"}
	case errors.Is(err, brokerclient.ErrConflict):
		return fileFailure{status: http.StatusConflict, detail: with("conflict")}
	case errors.Is(err, brokerclient.ErrTooLarge):
		return fileFailure{status: http.StatusRequestEntityTooLarge, detail: fmt.Sprintf("a file may be at most %d bytes", broker.MaxFileBytes)}
	case errors.Is(err, brokerclient.ErrUnprocessable):
		return fileFailure{status: http.StatusUnprocessableEntity, detail: with("the entry is not of the kind this needs")}
	case errors.Is(err, brokerclient.ErrBusy):
		wait := filesRetryAfter
		if be != nil && be.RetryAfter > 0 {
			wait = be.RetryAfter
		}
		return fileFailure{status: http.StatusServiceUnavailable, detail: "the files service is busy; try again", retryAfter: wait}
	case errors.Is(err, brokerclient.ErrUnavailable):
		return fileFailure{status: http.StatusServiceUnavailable, detail: "the files service did not answer; the change may or may not have been made, so list the folder before retrying"}
	case errors.Is(err, brokerclient.ErrUnauthorized):
		// The API's own token is wrong: a deployment fault, not the caller's.
		return fileFailure{status: http.StatusBadGateway, detail: "the files service refused this server's credentials"}
	}
	return fileFailure{status: http.StatusBadGateway, detail: "the files service failed"}
}

// failure classifies err and, for a 404, finds out whether the project's
// folder itself is missing (the files claim is not provisioned yet), which
// is the one case where saying so is true. Any other answer to that probe,
// an error included, leaves the plain text.
func (a *FilesWriteAPI) failure(ctx context.Context, project string, err error) fileFailure {
	f := classifyFileError(err)
	if f.status == http.StatusNotFound {
		if _, perr := a.files.Stat(ctx, project, ""); errors.Is(perr, brokerclient.ErrNotFound) {
			f.detail = "the project's files are not provisioned yet"
		}
	}
	return f
}

// fileErr is err as a Huma error, for the routes that answer through Huma.
func (a *FilesWriteAPI) fileErr(ctx context.Context, op, project string, err error) error {
	f := a.failure(ctx, project, err)
	a.logFailure(ctx, op, project, f, err)
	e := huma.NewError(f.status, f.detail)
	if f.retryAfter > 0 {
		return huma.ErrorWithHeaders(e, http.Header{"Retry-After": {retryAfterValue(f.retryAfter)}})
	}
	return e
}

func retryAfterValue(d time.Duration) string {
	s := int((d + time.Second - 1) / time.Second)
	if s < 1 {
		s = 1
	}
	return strconv.Itoa(s)
}

// logFailure logs a failure that is the server's, not the caller's, at
// error, and the rest at debug (a caller's conflict is not an alarm).
func (a *FilesWriteAPI) logFailure(ctx context.Context, op, project string, f fileFailure, err error) {
	fields := []zap.Field{zap.String("request_id", RequestIDFromContext(ctx)), zap.String("op", op), zap.String("project", project), zap.Int("status", f.status), zap.Error(err)}
	if f.status >= 500 && f.status != http.StatusRequestTimeout {
		a.log.Error("project files write failed", fields...)
		return
	}
	a.log.Debug("project files write refused", fields...)
}

// audit logs one successful write with who made it.
func (a *FilesWriteAPI) audit(ctx context.Context, op, project, path string) {
	actor, _ := actorFromContext(ctx)
	a.log.Info("project files write", zap.String("request_id", RequestIDFromContext(ctx)), zap.String("op", op), zap.String("project", project), zap.String("actor", actor), zap.String("path", path))
}

// UploadProjectFileInput is the request of POST .../files/content.
type UploadProjectFileInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Path      string `query:"path" minLength:"1" maxLength:"4096" doc:"The new file's path inside the project, no leading or trailing slash."`
	Parents   bool   `query:"parents" required:"false" doc:"Create missing parent directories; otherwise a missing parent is a 404."`
}

// ReplaceProjectFileInput is the request of PUT .../files/content.
type ReplaceProjectFileInput struct {
	ProjectID      string `path:"projectID" doc:"The project's id or its slug."`
	Path           string `query:"path" minLength:"1" maxLength:"4096" doc:"The file's path inside the project."`
	Overwrite      bool   `query:"overwrite" required:"false" doc:"Replace the file whatever it holds, creating it if it is missing."`
	ExpectedSHA256 string `query:"expected_sha256" required:"false" pattern:"^[0-9a-f]{64}$" doc:"Replace the file only if its current content has this SHA-256 (lowercase hex); 409 when it differs or the file is missing. It holds even with overwrite=true."`
}

// Upload is POST /api/v1/projects/{projectID}/files/content: a new file,
// never over an existing one (409). The body is the file, streamed to the
// broker as it arrives.
func (a *FilesWriteAPI) Upload(ctx context.Context, in *UploadProjectFileInput) (*huma.StreamResponse, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	project, err := filesProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	return a.stream("upload", project, in.Path, brokerclient.WriteOptions{Parents: in.Parents}), nil
}

// Replace is PUT /api/v1/projects/{projectID}/files/content: replaces a
// file, guarded by expected_sha256 or by an explicit overwrite=true.
func (a *FilesWriteAPI) Replace(ctx context.Context, in *ReplaceProjectFileInput) (*huma.StreamResponse, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	project, err := filesProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if !in.Overwrite && in.ExpectedSHA256 == "" {
		return nil, huma.Error422UnprocessableEntity("replacing a file needs expected_sha256 (the file's current SHA-256) or overwrite=true")
	}
	return a.stream("replace", project, in.Path, brokerclient.WriteOptions{Overwrite: in.Overwrite, ExpectedSHA256: in.ExpectedSHA256}), nil
}

// stream answers an upload. Huma reads no request body for an operation
// that declares none, so the handler reaches the body only here, through the
// stream's context, and hands it to the broker as a reader: the API never
// holds the file. The success or the failure is written by hand, since
// nothing can be written before the broker answers.
func (a *FilesWriteAPI) stream(op, project, path string, opt brokerclient.WriteOptions) *huma.StreamResponse {
	return &huma.StreamResponse{Body: func(hctx huma.Context) {
		r, _ := humachi.Unwrap(hctx)
		ctx := hctx.Context()
		fail := func(err error, f fileFailure) {
			a.logFailure(ctx, op, project, f, err)
			if f.retryAfter > 0 {
				hctx.SetHeader("Retry-After", retryAfterValue(f.retryAfter))
			}
			writeFileProblem(hctx, f.status, f.detail)
		}
		// The size is the request's Content-Length, -1 for a chunked body.
		// A known size over the cap is refused before a byte is read; an
		// unknown one is cut by the broker, whose 413 comes back here.
		size := r.ContentLength
		if size > broker.MaxFileBytes {
			err := &brokerclient.Error{Kind: brokerclient.ErrTooLarge, Status: http.StatusRequestEntityTooLarge}
			fail(err, classifyFileError(err))
			return
		}
		body := &watchedBody{r: r.Body}
		entry, created, err := a.files.Upload(ctx, project, path, body, size, opt)
		if err != nil {
			// A body that ended before its Content-Length (or broke) is the
			// client's doing, and the broker stores nothing for it; the
			// client library reports it as an unreachable broker, which
			// would send the caller off to check a service that is fine.
			if body.err != nil && !errors.Is(err, context.Canceled) {
				f := fileFailure{status: http.StatusBadRequest, detail: "the upload ended early; nothing was stored"}
				fail(err, f)
				return
			}
			fail(err, a.failure(ctx, project, err))
			return
		}
		a.audit(ctx, op, project, path)
		status := http.StatusOK
		if created {
			status = http.StatusCreated
		}
		writeFileJSON(hctx, status, projectFileEntry(entry))
	}}
}

// watchedBody remembers a read error from the client's request body other
// than the normal end, so an upload that failed because the client stopped
// sending can be told from one that failed at the broker.
type watchedBody struct {
	r   io.Reader
	err error
}

func (w *watchedBody) Read(p []byte) (int, error) {
	n, err := w.r.Read(p)
	if err != nil && err != io.EOF {
		w.err = err
	}
	return n, err
}

// Close lets the client close the body when its deadline passes, which wakes
// a Read blocked on a slow sender.
func (w *watchedBody) Close() error {
	if c, ok := w.r.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

// writeFileJSON answers a stream route with a JSON body.
func writeFileJSON(hctx huma.Context, status int, v any) {
	hctx.SetHeader("Content-Type", "application/json")
	hctx.SetStatus(status)
	_ = json.NewEncoder(hctx.BodyWriter()).Encode(v)
}

// writeFileProblem answers a stream route with the same problem document
// Huma writes for a returned error.
func writeFileProblem(hctx huma.Context, status int, detail string) {
	hctx.SetHeader("Content-Type", "application/problem+json")
	hctx.SetStatus(status)
	_ = json.NewEncoder(hctx.BodyWriter()).Encode(map[string]any{
		"title": http.StatusText(status), "status": status, "detail": detail,
	})
}

// MkdirProjectDirInput is the request of POST .../files/mkdir.
type MkdirProjectDirInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Path      string `query:"path" minLength:"1" maxLength:"4096" doc:"The directory's path inside the project."`
	Parents   bool   `query:"parents" required:"false" doc:"Create missing parent directories too."`
}

// MkdirProjectDirOutput is the response of POST .../files/mkdir.
type MkdirProjectDirOutput struct {
	Body ProjectFileEntry
}

// Mkdir is POST /api/v1/projects/{projectID}/files/mkdir. A directory that
// already exists is success; anything else at the path is a 409.
func (a *FilesWriteAPI) Mkdir(ctx context.Context, in *MkdirProjectDirInput) (*MkdirProjectDirOutput, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	project, err := filesProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	e, err := a.files.Mkdir(ctx, project, in.Path, in.Parents)
	if err != nil {
		return nil, a.fileErr(ctx, "mkdir", project, err)
	}
	a.audit(ctx, "mkdir", project, in.Path)
	return &MkdirProjectDirOutput{Body: projectFileEntry(e)}, nil
}

// MoveProjectEntryInput is the request of POST .../files/move.
type MoveProjectEntryInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	From      string `query:"from" minLength:"1" maxLength:"4096" doc:"The path to move."`
	To        string `query:"to" minLength:"1" maxLength:"4096" doc:"Where it goes; its parent must exist."`
	Overwrite bool   `query:"overwrite" required:"false" doc:"Replace a file already at to. A directory is never replaced, and a directory never replaces a file."`
}

// MoveProjectEntryOutput is the response of POST .../files/move.
type MoveProjectEntryOutput struct {
	// Status is the success status Register applies.
	Status int
}

// Move is POST /api/v1/projects/{projectID}/files/move: a rename inside the
// project.
func (a *FilesWriteAPI) Move(ctx context.Context, in *MoveProjectEntryInput) (*MoveProjectEntryOutput, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	project, err := filesProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := a.files.Move(ctx, project, in.From, in.To, in.Overwrite); err != nil {
		return nil, a.fileErr(ctx, "move", project, err)
	}
	a.audit(ctx, "move", project, in.From+" -> "+in.To)
	return &MoveProjectEntryOutput{}, nil
}

// DeleteProjectEntryInput is the request of DELETE .../files/entry.
type DeleteProjectEntryInput struct {
	ProjectID string `path:"projectID" doc:"The project's id or its slug."`
	Path      string `query:"path" minLength:"1" maxLength:"4096" doc:"The file or directory to delete."`
	Recursive bool   `query:"recursive" required:"false" doc:"Needed for a directory, even an empty one (409 without it). A partly failed recursive delete may leave part of the tree gone."`
}

// DeleteProjectEntryOutput is the response of DELETE .../files/entry.
type DeleteProjectEntryOutput struct {
	// Status is the success status Register applies.
	Status int
}

// DeleteEntry is DELETE /api/v1/projects/{projectID}/files/entry.
func (a *FilesWriteAPI) DeleteEntry(ctx context.Context, in *DeleteProjectEntryInput) (*DeleteProjectEntryOutput, error) {
	if err := a.ready(); err != nil {
		return nil, err
	}
	project, err := filesProject(in.ProjectID)
	if err != nil {
		return nil, err
	}
	if err := a.files.DeleteEntry(ctx, project, in.Path, in.Recursive); err != nil {
		return nil, a.fileErr(ctx, "delete", project, err)
	}
	a.audit(ctx, "delete", project, in.Path)
	return &DeleteProjectEntryOutput{}, nil
}
