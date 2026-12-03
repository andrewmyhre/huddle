package server

import (
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
)

// Project file links (IMM-2447). A person pastes or shares
// /files/{project}/{path...}, so the URL does not advertise an API call. The
// route answers exactly what GET .../files/content does: same permission
// (ProjectFiles: Read in the project, checked by the guard), same headers, CSP
// and inline allow-list (both go through openFile and streamFile).
//
// {project} is an id or a slug. The guard resolves a slug as it does for every
// project route: in the organization named by the Huddle-Organization header
// or the organization query parameter, else the signed-in caller's only one.
// A browser link carries no header, so a slug works there for a caller with
// one organization (or with ?organization=...), and an id always works. The
// UI copies links with the id.
//
// With ?view=1 the link is the stable chromeless view of the file (IMM-2685):
// it mints a view token and redirects (302) to /view/{token}/{path}
// (projectfiles_view.go).
const (
	// ProjectFileLinkPrefix is the first path segment of a link. "files" is a
	// reserved slug for that reason (reservedSlugs).
	ProjectFileLinkPrefix = "/files"
	// ProjectFileLinkPath is the chi pattern of a link; the path is the
	// wildcard.
	ProjectFileLinkPath = ProjectFileLinkPrefix + "/{" + ProjectIDParam + "}/*"
)

// LinkHandler serves GET /files/{project}/{path...}. The guard has already
// run (RegisterHandler), and has rewritten a slug to the project's id in the
// route params.
func (a *ProjectFilesAPI) LinkHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		// The wildcard is the raw path when the client escaped anything, so
		// the file path is cut from the decoded URL path instead: after
		// /files/ and one segment, which holds no slash.
		rest := strings.TrimPrefix(r.URL.Path, ProjectFileLinkPrefix+"/")
		_, p, _ := strings.Cut(rest, "/")
		project := chi.URLParam(r, ProjectIDParam)
		if r.URL.Query().Get("view") == "1" {
			a.viewRedirect(w, r, project, p)
			return
		}
		f, err := a.openFile(ctx, project, p, r.Header.Get("Range"), r.Header.Get("If-Range"), false)
		if err != nil {
			status, detail := http.StatusInternalServerError, "the request failed"
			if se, ok := err.(huma.StatusError); ok {
				status, detail = se.GetStatus(), se.Error()
			}
			writeProblem(w, status, detail)
			return
		}
		a.streamFile(ctx, f, w.Header().Set, w.WriteHeader, w)
	})
}
