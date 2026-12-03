package main

import (
	"net/http"

	"github.com/andrewmyhre/huddle/server"
)

// The permission each project files write route needs, checked in the
// project's domain. A Contributor and every role above it hold all four
// verbs; no project token role holds any (IMM-2427).
var (
	projectFilesCreate = server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: server.Create})
	projectFilesPatch  = server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: server.Patch})
	projectFilesDelete = server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: server.Delete})
)

// registerFilesWrite registers the project files write routes (IMM-2427).
func registerFilesWrite(router *server.Router, a *server.FilesWriteAPI) error {
	const tail = " 503 when the files broker is not configured or is busy (a busy one sends Retry-After), 408 when an upload stalls, 413 over 25 MiB, 403 when the entry's own permissions refuse, 404 when the project's files are not provisioned."
	for _, r := range []func() error{
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "upload-project-file",
				Method:      http.MethodPost,
				Path:        server.FilesUploadPath,
				Summary:     "Upload a new file to a project",
				Description: "The request body is the file, streamed to the files broker and never held by the API (send a Content-Length, or a chunked body the broker cuts at 25 MiB). Answers 201 with the stored entry and its sha256. Never replaces: an existing file or directory at the path is 409 (use PUT with expected_sha256 or overwrite=true). parents=true creates missing directories. Needs ProjectFiles: Create in the project." + tail,
				Tags:        []string{"files"},
				Permission:  projectFilesCreate,
				FileBody:    true,
			}, a.Upload)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "replace-project-file",
				Method:      http.MethodPut,
				Path:        server.FilesUploadPath,
				Summary:     "Replace a file in a project",
				Description: "The request body is the new content, streamed as for POST. Needs expected_sha256 (the file is replaced only if it still has that hash, else 409; a missing file is 409 too) or overwrite=true (replaced whatever it holds, created if missing, answering 201 then); with neither it is 422. A directory at the path is 409. A reader sees the old file or the whole new one. Needs ProjectFiles: Patch in the project." + tail,
				Tags:        []string{"files"},
				Permission:  projectFilesPatch,
				FileBody:    true,
			}, a.Replace)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID: "make-project-directory",
				Method:      http.MethodPost,
				Path:        server.FilesMkdirPath,
				Summary:     "Make a directory in a project",
				Description: "An existing directory is success (200 with its entry); a file or anything else at the path is 409; a missing parent is 404 unless parents=true. Needs ProjectFiles: Create in the project." + tail,
				Tags:        []string{"files"},
				Permission:  projectFilesCreate,
			}, a.Mkdir)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "move-project-file",
				Method:        http.MethodPost,
				Path:          server.FilesMovePath,
				Summary:       "Move or rename a file or directory in a project",
				Description:   "A rename inside the project; answers 204. 409 when to exists and overwrite is not true, when to is a directory, or when a directory would replace a file; 400 for the same path, a path into itself or the root. Needs ProjectFiles: Patch in the project." + tail,
				Tags:          []string{"files"},
				Permission:    projectFilesPatch,
				DefaultStatus: http.StatusNoContent,
			}, a.Move)
		},
		func() error {
			return server.Register(router, server.Operation{
				OperationID:   "delete-project-file",
				Method:        http.MethodDelete,
				Path:          server.FilesEntryPath,
				Summary:       "Delete a file or directory in a project",
				Description:   "Answers 204. A directory needs recursive=true, even an empty one (409 otherwise); a symlink is unlinked, never followed. A recursive delete can complete partly. Needs ProjectFiles: Delete in the project." + tail,
				Tags:          []string{"files"},
				Permission:    projectFilesDelete,
				DefaultStatus: http.StatusNoContent,
			}, a.DeleteEntry)
		},
	} {
		if err := r(); err != nil {
			return err
		}
	}
	return nil
}
