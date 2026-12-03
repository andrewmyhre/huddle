package skills

import (
	"io/fs"
	"strconv"
)

func itoa(i int) string { return strconv.Itoa(i) }

// fsMode turns unix mode bits (as a zip stores them) into an fs.FileMode.
func fsMode(unix uint32) fs.FileMode {
	m := fs.FileMode(unix & 0o777)
	switch unix & 0o170000 {
	case 0o120000:
		m |= fs.ModeSymlink
	case 0o040000:
		m |= fs.ModeDir
	}
	return m
}
