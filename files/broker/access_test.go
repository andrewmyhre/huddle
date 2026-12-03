package broker_test

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/andrewmyhre/huddle/files/broker"
)

// The folder csi-driver-nfs makes as root:root 0755.
// The broker at 10001:10001 is "other", which has no write bit (IMM-2561).
// Fixed ids, not the test user's, so the table holds when CI runs as root.
func TestCanWriteDirModes(t *testing.T) {
	const owner, group, broker10001 = 1000, 5, 10001
	cases := []struct {
		name   string
		mode   os.FileMode
		uid    uint32
		groups []uint32
		want   bool
	}{
		{"0755 seen by 10001 (the incident)", 0o755, broker10001, []uint32{broker10001}, false},
		{"0777 seen by 10001 (world-writable folder)", 0o777, broker10001, []uint32{broker10001}, true},
		{"0775 other uid, other group", 0o775, broker10001, []uint32{broker10001}, false},
		{"0775 group member", 0o775, broker10001, []uint32{broker10001, group}, true},
		{"0755 owner", 0o755, owner, nil, true},
		{"0577 owner lacks write although other has it", 0o577, owner, nil, false},
		{"0757 group lacks write although other has it", 0o757, broker10001, []uint32{group}, false},
		{"0733 other has w and x", 0o733, broker10001, nil, true},
		{"0772 other has w without x", 0o772, broker10001, nil, false},
		{"0754 other has r only", 0o754, broker10001, nil, false},
		{"uid 0 passes", 0o500, 0, nil, true},
	}
	for _, c := range cases {
		if got := broker.CanWriteDir(c.mode, owner, group, c.uid, c.groups); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// FolderAccess stats the real folder and applies the identity.
func TestFolderAccessPlumbing(t *testing.T) {
	root := t.TempDir()
	st, err := broker.OpenStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	d := filepath.Join(root, broker.ProjectFolder(P1))
	if err := os.Mkdir(d, 0o755); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(d)
	owner := fi.Sys().(*syscall.Stat_t)
	st.Identity = func() (uint32, uint32, []uint32) { return owner.Uid + 1, owner.Gid + 1, nil }
	for mode, want := range map[os.FileMode]bool{0o755: false, 0o777: true} {
		os.Chmod(d, mode)
		a, ok := st.FolderAccess(P1)
		if !ok || a.Writable != want || a.Mode.Perm() != mode || a.UID != owner.Uid || a.GID != owner.Gid || a.BrokerUID != owner.Uid+1 {
			t.Errorf("mode %v: ok=%v %+v, want writable %v", mode, ok, a, want)
		}
	}
	if _, ok := st.FolderAccess("not-a-project"); ok {
		t.Error("bad id answered")
	}
	if _, ok := st.FolderAccess(P2); ok {
		t.Error("missing folder answered")
	}
}

// A 403 on a write logs the folder's owner and mode: an Error naming the
// missing ACL when the folder's mode bits shut the broker out, a Warn when
// they do not (the refusal came from something inside).
func TestForbiddenWriteLogsFolderAccess(t *testing.T) {
	for _, c := range []struct {
		name  string
		mode  os.FileMode
		level string
		want  []string
	}{
		{"too tight", 0o755, "level=ERROR", []string{"default ACL g:huddle-files:rwx", "folder_mode=-rwxr-xr-x"}},
		{"open", 0o777, "level=WARN", []string{"inside a project folder", "folder_mode=-rwxrwxrwx"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := t.TempDir()
			st, err := broker.OpenStore(root)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			d := filepath.Join(root, broker.ProjectFolder(P1))
			os.Mkdir(d, 0o755)
			os.Chmod(d, c.mode)
			fi, _ := os.Stat(d)
			own := fi.Sys().(*syscall.Stat_t)
			st.Identity = func() (uint32, uint32, []uint32) { return own.Uid + 1, own.Gid + 1, nil }
			st.Fault = func(op string) error {
				if op == "mkdir" {
					return syscall.EACCES
				}
				return nil
			}
			var buf bytes.Buffer
			srv, err := broker.NewServer(st, tok, slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
			if err != nil {
				t.Fatal(err)
			}
			ts := httptest.NewServer(srv.Handler())
			defer ts.Close()
			req, _ := http.NewRequest("POST", ts.URL+"/v1/projects/"+P1+"/mkdir?path=a", nil)
			req.Header.Set("Authorization", "Bearer "+tok)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 403 {
				t.Fatalf("status %d", resp.StatusCode)
			}
			log := buf.String()
			var line string
			for _, l := range strings.Split(log, "\n") {
				if strings.Contains(l, "files write refused") {
					line = l
				}
			}
			if !strings.Contains(line, c.level) {
				t.Fatalf("want %s in %q", c.level, log)
			}
			for _, w := range c.want {
				if w == "broker_uid=10001" {
					continue
				}
				if !strings.Contains(line, w) {
					t.Errorf("log lacks %q: %s", w, line)
				}
			}
		})
	}
}
