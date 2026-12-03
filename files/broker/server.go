package broker

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"time"
)

// MinTokenBytes is the shortest bearer token the broker accepts.
const MinTokenBytes = 32

// DefaultMaxInFlight bounds concurrent file operations per process.
const DefaultMaxInFlight = 64

// DefaultProgressTimeout is how long one response write may take. It is
// re-armed before every chunk of a download, so a slow reader is cut off
// after this long without progress rather than holding an fd forever.
const DefaultProgressTimeout = 30 * time.Second

// MinUploadRate is the slowest sustained upload the broker waits for.
const MinUploadRate = 64 << 10 // bytes per second

// UploadFloor is added to the time a maximum-size file needs at
// MinUploadRate.
const UploadFloor = 30 * time.Second

// DefaultMaxUploadDuration is the total time one upload may take: the
// floor plus MaxFileBytes at MinUploadRate (430s). A client sending a byte
// every few seconds beats ProgressTimeout forever but not this.
const DefaultMaxUploadDuration = UploadFloor + time.Duration(MaxFileBytes/MinUploadRate)*time.Second

// maxBodyBytes caps the body of every route except an upload: those take
// their arguments in the query string, so a client that sends a body is
// capped.
const maxBodyBytes = 1 << 10

// CheckToken trims the token and enforces the minimum length.
func CheckToken(t string) (string, error) {
	t = strings.TrimSpace(t)
	if len(t) < MinTokenBytes {
		return "", fmt.Errorf("broker: auth token must be at least %d bytes", MinTokenBytes)
	}
	return t, nil
}

// Server is the HTTP face of a Store.
type Server struct {
	store *Store
	token string
	log   *slog.Logger

	// MaxInFlight caps concurrent list/stat/content/download operations;
	// the next one answers 503. Read by Handler.
	MaxInFlight int
	// MaxUploadDuration caps one upload's total time however steadily it
	// trickles (see DefaultMaxUploadDuration).
	MaxUploadDuration time.Duration
	// ProgressTimeout is the per-write deadline (see DefaultProgressTimeout).
	ProgressTimeout time.Duration
	// MaxZipDuration caps one zip stream or preflight walk in total (see
	// DefaultMaxZipDuration).
	MaxZipDuration time.Duration
	// MaxConcurrentZips caps zip streams (not preflights) at once; the next
	// answers 503 (DefaultMaxConcurrentZips).
	MaxConcurrentZips int

	sem      chan struct{}
	zipSem   chan struct{}
	inflight atomic.Int64
}

// Store is the filesystem core the server fronts.
func (s *Server) Store() *Store { return s.store }

// InFlight is the number of file operations currently running.
func (s *Server) InFlight() int { return int(s.inflight.Load()) }

// NewServer builds the handler. An empty token is an error: the broker must
// never serve unauthenticated.
func NewServer(store *Store, token string, log *slog.Logger) (*Server, error) {
	token, err := CheckToken(token)
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Server{store: store, token: token, log: log, MaxInFlight: DefaultMaxInFlight, ProgressTimeout: DefaultProgressTimeout, MaxUploadDuration: DefaultMaxUploadDuration, MaxZipDuration: DefaultMaxZipDuration, MaxConcurrentZips: DefaultMaxConcurrentZips}, nil
}

// Handler routes:
//
//	GET /healthz                              no auth
//	GET /v1/projects/{project}/list?path=     directory listing
//	GET /v1/projects/{project}/stat?path=     one entry
//	GET /v1/projects/{project}/content?path=  raw bytes, Range supported
//	GET /v1/projects/{project}/download?path= same, Content-Disposition: attachment
//	GET /v1/projects/{project}/zip/preflight?path=&path=  what a zip would hold, against the caps
//	GET /v1/projects/{project}/zip?path=&path=  one zip of the paths, streamed
//	PUT /v1/projects/{project}                ensure the project folder exists
//	DELETE /v1/projects/{project}             remove the project folder
//	PUT /v1/projects/{project}/content?path=&overwrite=&expectedSha256=&parents=  upload (body is the file)
//	POST /v1/projects/{project}/mkdir?path=&parents=
//	POST /v1/projects/{project}/move?from=&to=&overwrite=
//	DELETE /v1/projects/{project}/entry?path=&recursive=
func (s *Server) Handler() http.Handler {
	s.sem = make(chan struct{}, max(s.MaxInFlight, 1))
	s.zipSem = make(chan struct{}, max(s.MaxConcurrentZips, 1))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/projects/{project}/list", s.limited(maxBodyBytes, s.list))
	mux.HandleFunc("GET /v1/projects/{project}/stat", s.limited(maxBodyBytes, s.stat))
	mux.HandleFunc("GET /v1/projects/{project}/content", s.limited(maxBodyBytes, func(w http.ResponseWriter, r *http.Request) { s.content(w, r, false) }))
	mux.HandleFunc("GET /v1/projects/{project}/download", s.limited(maxBodyBytes, func(w http.ResponseWriter, r *http.Request) { s.content(w, r, true) }))
	mux.HandleFunc("GET /v1/projects/{project}/zip/preflight", s.limited(maxBodyBytes, s.zipPreflight))
	mux.HandleFunc("GET /v1/projects/{project}/zip", s.limited(maxBodyBytes, s.zip))
	s.writeRoutes(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Write([]byte("ok\n"))
			return
		}
		if !s.authorized(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="huddle-files"`)
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// limited admits at most MaxInFlight operations at once and arms the write
// deadline. A full broker answers 503 at once rather than queueing.
func (s *Server) limited(bodyMax int64, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		select {
		case s.sem <- struct{}{}:
		default:
			w.Header().Set("Retry-After", "1")
			writeErr(w, http.StatusServiceUnavailable, "busy")
			return
		}
		s.inflight.Add(1)
		defer func() { s.inflight.Add(-1); <-s.sem }()
		r.Body = http.MaxBytesReader(w, r.Body, bodyMax)
		rc := http.NewResponseController(w)
		rc.SetWriteDeadline(time.Now().Add(s.ProgressTimeout))
		h(&progressWriter{ResponseWriter: w, rc: rc, d: s.ProgressTimeout}, r)
	}
}

// progressWriter re-arms the write deadline before every chunk.
type progressWriter struct {
	http.ResponseWriter
	rc *http.ResponseController
	d  time.Duration
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.rc.SetWriteDeadline(time.Now().Add(p.d))
	return p.ResponseWriter.Write(b)
}

func (p *progressWriter) Unwrap() http.ResponseWriter { return p.ResponseWriter }

func (s *Server) authorized(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const p = "Bearer "
	if len(h) < len(p) || !strings.EqualFold(h[:len(p)], p) {
		return false
	}
	got := sha256.Sum256([]byte(h[len(p):]))
	want := sha256.Sum256([]byte(s.token))
	return subtle.ConstantTimeCompare(got[:], want[:]) == 1
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, ErrorResponse{Error: msg})
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	if c := Cause(err); c != nil {
		// Provoked by what an agent left in its folder: not a fault.
		s.log.Debug("files request refused", "path", r.URL.Path, "cause", c)
	}
	switch {
	case errors.Is(err, ErrBadProject), errors.Is(err, ErrBadPath):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotFound):
		writeErr(w, http.StatusNotFound, "not found")
	case errors.Is(err, ErrConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, ErrForbidden):
		s.logForbidden(r)
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, ErrSlowUpload):
		writeErr(w, http.StatusRequestTimeout, err.Error())
	case errors.Is(err, ErrTooLarge):
		writeErr(w, http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, ErrBadBody):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, ErrNotDir), errors.Is(err, ErrNotFile):
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
	default:
		s.log.Error("files request failed", "path", r.URL.Path, "err", err)
		writeErr(w, http.StatusInternalServerError, "internal error")
	}
}

// logForbidden records why a write was refused (IMM-2561). A folder whose
// mode bits and ACL do not let the broker write is a deployment fault (the
// namespace folder lacks its default ACL), so it is an error naming the owner
// and mode; a writable
// folder means the refusal came from something inside it (an agent's chmod),
// which is a warning.
func (s *Server) logForbidden(r *http.Request) {
	project := r.PathValue("project")
	a, ok := s.store.FolderAccess(project)
	if !ok {
		s.log.Warn("files write refused: permission denied", "path", r.URL.Path)
		return
	}
	attrs := []any{"path", r.URL.Path, "folder_uid", a.UID, "folder_gid", a.GID, "folder_mode", a.Mode.Perm().String(), "broker_uid", a.BrokerUID, "broker_gid", a.BrokerGID}
	if a.Writable {
		s.log.Warn("files write refused: permission denied inside a project folder the broker may write", attrs...)
		return
	}
	s.log.Error("files write refused: the project folder is not writable by the broker; the namespace folder on the host is missing its default ACL g:huddle-files:rwx (run scripts/owner/huddle-files-host-setup.sh --acl-ns <agents namespace>, deploy/prod/README.md step 10)", attrs...)
}

func (s *Server) list(w http.ResponseWriter, r *http.Request) {
	resp, err := s.store.List(r.PathValue("project"), r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) stat(w http.ResponseWriter, r *http.Request) {
	e, err := s.store.Stat(r.PathValue("project"), r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) content(w http.ResponseWriter, r *http.Request, attach bool) {
	f, err := s.store.OpenFile(r.PathValue("project"), r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	defer f.Close()
	h := w.Header()
	// Never let net/http sniff: the API owns the real Content-Type.
	h.Set("Content-Type", "application/octet-stream")
	h.Set(MediaTypeHeader, f.MediaType)
	h.Set("X-Content-Type-Options", "nosniff")
	if attach {
		h.Set("Content-Disposition", "attachment")
	}
	http.ServeContent(w, r, "", f.Info.ModTime(), f.File)
}
