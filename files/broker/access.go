package broker

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// FolderAccess describes a project folder against the identity the broker
// runs as (IMM-2561). csi-driver-nfs makes the folder root:root 0755, and only the namespace
// folder's default ACL g:huddle-files:rwx lets the broker in; without it a broker at uid 10001 then gets
// EACCES on every write. The answer to a client is a bare 403, so the broker
// logs this alongside it: whoever reads the log sees the owner, the mode and
// whether the mode bits alone let the broker write (an ACL can still allow it: this reads mode bits only), without a shell on the host.
type FolderAccess struct {
	UID, GID uint32
	Mode     fs.FileMode
	// BrokerUID, BrokerGID and BrokerGroups are the process's identity.
	BrokerUID, BrokerGID uint32
	BrokerGroups         []uint32
	// Writable is canWriteDir over the fields above, or, when that says no,
	// access(2) for write and search (which applies an ACL). It is a
	// diagnosis, never a gate.
	Writable bool
}

// canWriteDir reports whether a process with the given identity may create
// and remove entries in a directory by its owner, group and other mode bits
// (write and search are both needed). uid 0 passes, as on a local filesystem.
func canWriteDir(mode fs.FileMode, owner, group, uid uint32, gids []uint32) bool {
	if uid == 0 {
		return true
	}
	perm := mode.Perm()
	var bits fs.FileMode
	switch {
	case uid == owner:
		bits = perm >> 6
	case containsGID(gids, group):
		bits = perm >> 3
	default:
		bits = perm
	}
	return bits&0o3 == 0o3
}

func containsGID(gids []uint32, g uint32) bool {
	for _, x := range gids {
		if x == g {
			return true
		}
	}
	return false
}

// FolderAccess stats the project folder and compares it with this process's
// identity. It returns false when the folder cannot be statted.
func (s *Store) FolderAccess(id string) (FolderAccess, bool) {
	if !projectIDRe.MatchString(id) {
		return FolderAccess{}, false
	}
	fi, err := s.root.Stat(ProjectFolder(id))
	if err != nil {
		return FolderAccess{}, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FolderAccess{}, false
	}
	a := FolderAccess{UID: st.Uid, GID: st.Gid, Mode: fi.Mode()}
	if s.Identity != nil {
		a.BrokerUID, a.BrokerGID, a.BrokerGroups = s.Identity()
	} else {
		a.BrokerUID, a.BrokerGID = uint32(os.Geteuid()), uint32(os.Getegid())
		a.BrokerGroups = []uint32{a.BrokerGID}
		if gs, err := os.Getgroups(); err == nil {
			for _, g := range gs {
				a.BrokerGroups = append(a.BrokerGroups, uint32(g))
			}
		}
	}
	a.Writable = canWriteDir(a.Mode, a.UID, a.GID, a.BrokerUID, a.BrokerGroups)
	if !a.Writable && s.Identity == nil {
		// The mode bits do not say: a default ACL (the namespace folder's
		// g:huddle-files:rwx) grants what they do not show. Ask the kernel,
		// which applies the ACL, for write and search on the real path.
		if syscall.Access(filepath.Join(s.root.Name(), ProjectFolder(id)), 0o3) == nil {
			a.Writable = true
		}
	}
	return a, true
}
