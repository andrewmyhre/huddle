// Package broker is the wire contract and the filesystem core of
// huddle-files, the always-on service that owns reads (IMM-2419) and,
// writes (IMM-2420) on the shared project files export. The API
// imports these types so both sides agree on the JSON.
package broker

import "time"

// MaxFileBytes is the hard cap on a single uploaded file. Writes (IMM-2420)
// enforce it. Reads do NOT: a download streams with HTTP Range support, so
// a file larger than the cap that was written some other way (an agent in
// its pod) is still readable, in ranges or whole.
const MaxFileBytes int64 = 25 << 20

// DefaultMaxEntries is how many entries one list response carries before
// it sets Truncated.
const DefaultMaxEntries = 5000

// MaxPathBytes bounds a relative path.
const MaxPathBytes = 4096

// Kind is what a directory entry is.
type Kind string

const (
	KindFile    Kind = "file"
	KindDir     Kind = "dir"
	KindSymlink Kind = "symlink"
	KindOther   Kind = "other"
)

// Entry is one directory entry or a stat result.
type Entry struct {
	Name      string    `json:"name"`
	Kind      Kind      `json:"kind"`
	Size      int64     `json:"size"`
	ModTime   time.Time `json:"modTime"`
	MediaType string    `json:"mediaType,omitempty"` // regular files, stat only
	SHA256    string    `json:"sha256,omitempty"`    // hex, set on the answer to an upload
}

// ListResponse is the body of the list route. Entries are sorted by name
// (bytewise). Truncated is true when more entries existed than the cap;
// the first Max entries by sort order are returned.
type ListResponse struct {
	Path      string  `json:"path"`
	Entries   []Entry `json:"entries"`
	Truncated bool    `json:"truncated"`
}

// ErrorResponse is the body of every non-2xx response.
type ErrorResponse struct {
	Error string `json:"error"`
}

// MediaTypeHeader carries the detected media type on content responses.
// Content-Type on those responses is always application/octet-stream: the
// API decides the real headers.
const MediaTypeHeader = "X-Huddle-Media-Type"

// Zip download (IMM-2428). The broker owns the filesystem and the
// confinement, so it also builds the archive: one request names up to
// MaxZipPaths paths and gets one streamed zip back.
const (
	// DefaultMaxZipBytes is the cap on the summed size of the files one zip
	// may hold (uncompressed).
	DefaultMaxZipBytes int64 = 512 << 20
	// DefaultMaxZipEntries is the cap on files plus directories in one zip.
	DefaultMaxZipEntries int64 = 10000
	// MaxZipPaths is how many paths one zip request may name.
	MaxZipPaths = 100
	// ZipScanFactor bounds a walk's raw directory reads at this many times
	// the entry cap, so skipped entries cannot make it spin.
	ZipScanFactor = 10
	// DefaultMaxConcurrentZips is how many zip streams run at once, apart
	// from the shared in-flight limit.
	DefaultMaxConcurrentZips = 4
	// MaxZipDepth is how deep a zip descends below a named directory;
	// deeper directories are skipped.
	MaxZipDepth = 64
	// DefaultMaxZipDuration is the total time one zip stream may take, so a
	// download cannot hold an in-flight slot for ever however steadily it
	// is read: 512 MiB at 0.6 MiB/s.
	DefaultMaxZipDuration time.Duration = 15 * time.Minute
)

// ZipPreflight is the answer of the zip preflight route: what a zip of the
// named paths would hold. When Exceeded is true the walk stopped at the
// first cap it crossed, so Files, Dirs and Bytes are lower bounds, and the
// zip itself would be refused (413).
type ZipPreflight struct {
	// Files is the regular files that would be added.
	Files int64 `json:"files"`
	// Dirs is the directories that would be added (as empty entries when
	// they hold nothing).
	Dirs int64 `json:"dirs"`
	// Bytes is the summed size of Files, uncompressed.
	Bytes int64 `json:"bytes"`
	// Skipped is what a zip leaves out: symlinks and special files met
	// while descending a directory, upload temp files, names that cannot be
	// a safe zip entry name, and directories deeper than MaxZipDepth.
	Skipped  int64 `json:"skipped"`
	MaxBytes int64 `json:"maxBytes"`
	// MaxEntries is the cap on Files plus Dirs.
	MaxEntries int64 `json:"maxEntries"`
	Exceeded   bool  `json:"exceeded"`
}
