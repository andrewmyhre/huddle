package main

import (
	"net/http"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/files/brokerclient"
	"github.com/andrewmyhre/huddle/server"
)

// The real broker client is every capability the files routes ask for; a
// change to one interface that it stops satisfying fails the build here
// instead of turning a configured broker into 503s at runtime.
var _ interface {
	server.ProjectFolders
	server.ProjectFileReader
	server.ProjectFileZipper
	server.FilesWriter
} = (*brokerclient.Client)(nil)

// fileReaderOf is the read routes' view of the files broker: nil when the
// broker is not configured (the routes then answer 503). A configured
// broker that cannot read is a wiring bug, so it is logged at error rather
// than left looking like a disabled one.
func fileReaderOf(folders server.ProjectFolders, log *zap.Logger) server.ProjectFileReader {
	if folders == nil {
		return nil
	}
	r, ok := folders.(server.ProjectFileReader)
	if !ok {
		log.Error("the files broker client cannot read files, so the project files routes answer 503")
		return nil
	}
	return r
}

// fileZipperOf is the zip routes' view of the files broker, with the same
// rules as fileReaderOf: nil when the broker is not configured, and an error
// log when a configured one cannot zip.
func fileZipperOf(folders server.ProjectFolders, log *zap.Logger) server.ProjectFileZipper {
	if folders == nil {
		return nil
	}
	z, ok := folders.(server.ProjectFileZipper)
	if !ok {
		log.Error("the files broker client cannot zip files, so the project zip routes answer 503")
		return nil
	}
	return z
}

// fileWriterOf is the write routes' view of the files broker, with the same
// rules: nil when the broker is not configured (the routes then answer 503),
// and an error log when a configured one cannot write, instead of looking
// like a disabled one.
func fileWriterOf(folders server.ProjectFolders, log *zap.Logger) server.FilesWriter {
	if folders == nil {
		return nil
	}
	w, ok := folders.(server.FilesWriter)
	if !ok {
		log.Error("the files broker client cannot write files, so the project files write routes answer 503")
		return nil
	}
	return w
}

// filesAPIs builds the read, zip and write routes over the files broker. All
// of them exist whether or not the broker does (without it they answer 503,
// IMM-2426, IMM-2427, IMM-2428); a configured broker that lacks a capability
// is logged at error for each one it lacks.
func filesAPIs(folders server.ProjectFolders, log *zap.Logger) (*server.ProjectFilesAPI, *server.FilesWriteAPI) {
	read := server.NewProjectFilesAPI(fileReaderOf(folders, log), log).WithZip(fileZipperOf(folders, log))
	return read, server.NewFilesWriteAPI(fileWriterOf(folders, log), log)
}

// projectFilesRead is the permission of the project files read routes
// (IMM-2426): held in the project, by Contributor and the roles above it.
var projectFilesRead = server.InProject(server.Permission{Resource: server.ProjectFiles, Verb: server.Read})

// registerProjectFilesRead registers the project files read routes.
func registerProjectFilesRead(router *server.Router, f *server.ProjectFilesAPI, sessions server.SessionStore) error {
	if err := server.NewFilesStreamReauth(router.Access, sessions, f); err != nil {
		return err
	}
	const note = " Needs ProjectFiles: Read in the project. 503 while the files broker is not configured or is busy or unreachable; 404 for a missing path; 422 when the entry is the wrong kind; 502 when the files service itself fails."
	if err := server.Register(router, server.Operation{
		OperationID: "list-project-files",
		Method:      http.MethodGet,
		Path:        server.ProjectFilesPath,
		Summary:     "List a directory of a project's files",
		Description: "A project whose folder is not provisioned yet lists as empty at the root." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
	}, f.ListFiles); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "stream-project-files",
		Method:      http.MethodGet,
		Path:        server.ProjectFilesStreamPath,
		Summary:     "Stream a directory's listing as server-sent events",
		Description: "text/event-stream (IMM-2563). `event: listing` with the same JSON as the list route, at once and then each time the directory's listing changes (the files broker is listed every 2 seconds, so a change by an agent in its volume shows, not only the API's own writes). `event: gone` (then the stream ends) when the directory no longer exists. A `: keep-alive` comment every 15 seconds, on which the credentials are checked again: access withdrawn ends the stream with `event: error` (reason unauthorized, retry false). At most 20 streams per user may be open (429). The stream ends after 5 minutes and the browser's EventSource reconnects. Errors before the stream opens are those of the list route." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
		EventStream: true,
	}, f.StreamFiles); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "view-project-file",
		Method:      http.MethodGet,
		Path:        server.ProjectFileContentPath,
		Summary:     "Read a project file for viewing",
		Description: "Streams the bytes. Always nosniff and a CSP of default-src 'none'; sandbox. Inline only for PNG, JPEG, GIF, WebP, AVIF and PDF; every other type, SVG and HTML included, is an attachment with Content-Type application/octet-stream. Range and If-Range are forwarded (206, 416)." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
	}, f.ViewFile); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "thumb-project-file",
		Method:      http.MethodGet,
		Path:        server.ProjectFileThumbPath,
		Summary:     "Read a bounded thumbnail of a project image",
		Description: "IMM-2852: a PNG, JPEG, GIF or WebP, scaled to at most w pixels on its longest side (w is 16 to 800, default 800, rounded up to 200, 400 or 800; never enlarged), turned upright by its EXIF orientation, answered as image/jpeg or, when it has transparency, image/png (a GIF is its first frame). The type is decided by the bytes: SVG, AVIF and anything else is 415. Authorization, path rules and headers are those of the content route (the file is opened through the same broker read first; nosniff and the sandbox CSP). 413 for an original over 20 MiB, 422 for a JPEG over 16 million pixels or 64 MiB of planes and (progressive) coefficient buffers worked out from its header, or any other type over 6 million (the headers are read before any pixel, for a WebP every frame's too) or that does not decode, 503 at once when 8 requests already wait for the single decode slot (and after 15 seconds of waiting), 504 when the decode takes over 15 seconds. A decode failure or timeout is remembered for a minute. The answer has an ETag of the file's identity (path, Last-Modified, size) and the width: If-None-Match answers 304. Thumbnails are cached in memory per API process (32 MiB, least recently used); a file that is replaced or moved is a different cache key." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
	}, f.ThumbFile); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "zip-project-files",
		Method:      http.MethodGet,
		Path:        server.ProjectFileZipPath,
		Summary:     "Download several files and directories as one zip",
		Description: "Repeat path for each item (1 to 100; the empty value is the whole project; a directory brings everything below it). Streamed from the files broker, never held by the API, always an attachment. Symlinks and special files met inside a directory are left out; entry names are relative to the project root. 413 before the first byte when the selection is over the size or entry limit (see the preflight); a failure after the stream starts cuts the connection, so the download fails instead of ending as a truncated zip." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
	}, f.Zip); err != nil {
		return err
	}
	if err := server.Register(router, server.Operation{
		OperationID: "zip-project-files-preflight",
		Method:      http.MethodGet,
		Path:        server.ProjectFileZipPreflightPath,
		Summary:     "Say what a zip of some paths would hold",
		Description: "Counts the files, directories and bytes of the same selection the zip route takes, and says whether it is over the limits (exceeded). An over-limit selection is a 200 here, with the limits, so a client can tell the person by how much; the zip route refuses it with 413." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
	}, f.ZipPreflight); err != nil {
		return err
	}
	return server.Register(router, server.Operation{
		OperationID: "download-project-file",
		Method:      http.MethodGet,
		Path:        server.ProjectFileDownloadPath,
		Summary:     "Download a project file",
		Description: "Like view, but always an attachment. Range and If-Range are forwarded." + note,
		Tags:        []string{"files"},
		Permission:  projectFilesRead,
	}, f.DownloadFile)
}

// registerProjectFileLink registers GET /files/{project}/{path...} (IMM-2447):
// the link form of the content route, with the same permission.
func registerProjectFileLink(router *server.Router, f *server.ProjectFilesAPI) error {
	return server.RegisterHandler(router, server.Operation{
		OperationID: "project-file-link",
		Method:      http.MethodGet,
		Path:        server.ProjectFileLinkPath,
		Summary:     "Open a project file by its link",
		Permission:  projectFilesRead,
	}, f.LinkHandler())
}

// registerProjectFileView registers GET /view/{token}/{path...} (IMM-2685):
// a project file served in a CSP sandbox. It is Public because the view
// token in the path is its credential: the handler verifies it and asks for
// ProjectFiles: Read for the token's user on every request. The session
// cookie is not the credential and the handler never reads it.
func registerProjectFileView(router *server.Router, f *server.ProjectFilesAPI) error {
	return server.RegisterHandler(router, server.Operation{
		OperationID: "project-file-view",
		Method:      http.MethodGet,
		Path:        server.ViewPath,
		Summary:     "View a project file in a sandbox",
		Permission:  server.Public,
	}, f.ViewHandler())
}
