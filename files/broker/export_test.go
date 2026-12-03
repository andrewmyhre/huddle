package broker

import (
	"io/fs"
	"time"
)

// ZipEntryName is zipEntryName for the external tests.
func ZipEntryName(s string) bool { return zipEntryName(s) }

func (s *Store) fixedModForTest() (t time.Time) { return }

// CanWriteDir is canWriteDir for the external tests.
func CanWriteDir(mode fs.FileMode, owner, group, uid uint32, gids []uint32) bool {
	return canWriteDir(mode, owner, group, uid, gids)
}
