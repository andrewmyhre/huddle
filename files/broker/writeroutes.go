package broker

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func (s *Server) writeRoutes(mux *http.ServeMux) {
	mux.HandleFunc("PUT /v1/projects/{project}", s.limited(maxBodyBytes, s.ensureProject))
	mux.HandleFunc("DELETE /v1/projects/{project}", s.limited(maxBodyBytes, s.deleteProject))
	mux.HandleFunc("PUT /v1/projects/{project}/content", s.limited(MaxFileBytes, s.upload))
	mux.HandleFunc("POST /v1/projects/{project}/mkdir", s.limited(maxBodyBytes, s.mkdir))
	mux.HandleFunc("POST /v1/projects/{project}/move", s.limited(maxBodyBytes, s.move))
	mux.HandleFunc("DELETE /v1/projects/{project}/entry", s.limited(maxBodyBytes, s.remove))
}

// boolParam reads a query flag: absent or "false" is false, "true" is true,
// anything else is a 400 so a typo never silently means "no".
func boolParam(r *http.Request, name string) (bool, error) {
	switch v := r.URL.Query().Get(name); v {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return false, fmt.Errorf("%w: %s must be true or false", ErrBadPath, name)
	}
}

// progressReader re-arms the read deadline before every read, so a slow but
// steady uploader is not cut off by the listener's flat ReadTimeout while a
// stalled one is, after ProgressTimeout without a byte.
type progressReader struct {
	io.Reader
	rc *http.ResponseController
	d  time.Duration
	// end is the absolute deadline for the whole body; zero means none.
	end time.Time
}

func (p *progressReader) Read(b []byte) (int, error) {
	now := time.Now()
	dl := now.Add(p.d)
	if !p.end.IsZero() {
		if !now.Before(p.end) {
			return 0, ErrSlowUpload
		}
		if p.end.Before(dl) {
			dl = p.end
		}
	}
	p.rc.SetReadDeadline(dl)
	return p.Reader.Read(b)
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	var o WriteOpts
	var err error
	if o.Overwrite, err = boolParam(r, "overwrite"); err == nil {
		o.Parents, err = boolParam(r, "parents")
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	o.ExpectedSHA256 = strings.ToLower(r.URL.Query().Get("expectedSha256"))
	if r.ContentLength > MaxFileBytes {
		// Refuse before reading a byte.
		s.fail(w, r, ErrTooLarge)
		return
	}
	body := &progressReader{Reader: r.Body, rc: http.NewResponseController(w), d: s.ProgressTimeout}
	if s.MaxUploadDuration > 0 {
		body.end = time.Now().Add(s.MaxUploadDuration)
	}
	e, created, err := s.store.Write(r.PathValue("project"), r.URL.Query().Get("path"), body, o)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	writeJSON(w, code, e)
}

func (s *Server) mkdir(w http.ResponseWriter, r *http.Request) {
	parents, err := boolParam(r, "parents")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	e, err := s.store.Mkdir(r.PathValue("project"), r.URL.Query().Get("path"), parents)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) move(w http.ResponseWriter, r *http.Request) {
	overwrite, err := boolParam(r, "overwrite")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	q := r.URL.Query()
	e, err := s.store.Move(r.PathValue("project"), q.Get("from"), q.Get("to"), overwrite)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	rec, err := boolParam(r, "recursive")
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if err := s.store.Delete(r.PathValue("project"), r.URL.Query().Get("path"), rec); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) ensureProject(w http.ResponseWriter, r *http.Request) {
	created, err := s.store.EnsureProject(r.PathValue("project"))
	if err != nil {
		s.fail(w, r, err)
		return
	}
	code := http.StatusOK
	if created {
		code = http.StatusCreated
	}
	writeJSON(w, code, map[string]bool{"created": created})
}

func (s *Server) deleteProject(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteProject(r.PathValue("project")); err != nil {
		s.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
