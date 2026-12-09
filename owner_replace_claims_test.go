package huddle

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeKubectl answers the three reads the script makes from fixed data and
// logs every other call to $KUBECTL_LOG, so a test sees what would be deleted.
const fakeKubectl = `#!/usr/bin/env bash
args="$*"
case "$args" in
  *"get storageclass"*)
    printf 'fast\trancher.io/local-path\nlonghorn\tdriver.longhorn.io\nnfs\tnfs.csi.k8s.io\n' ;;
  *"get pvc"*)
    printf 'project-00000000-0000-4000-8000-000000000001-sessions\tfast\n'
    printf 'project-00000000-0000-4000-8000-000000000002-sessions\tfast\n'
    printf 'project-00000000-0000-4000-8000-000000000003-sessions\tlonghorn\n'
    printf 'session-00000000-0000-4000-8000-000000000004-repos\tfast\n'
    printf 'project-00000000-0000-4000-8000-000000000005-files\tfast\n'
    printf 'claude-auth-00000000-0000-4000-8000-000000000006\tfast\n'
    printf 'project-00000000-0000-4000-8000-000000000007-sessions\t\n' ;;
  *"get pods"*)
    printf 'project-00000000-0000-4000-8000-000000000002-sessions\n\n' ;;
  *delete*) echo "$args" >>"$KUBECTL_LOG" ;;
  *) echo "unexpected kubectl call: $args" >&2; exit 1 ;;
esac
`

func runReplaceScript(t *testing.T, args ...string) (out string, deleted []string, err error) {
	t.Helper()
	dir := t.TempDir()
	if werr := os.WriteFile(filepath.Join(dir, "kubectl"), []byte(fakeKubectl), 0o755); werr != nil {
		t.Fatal(werr)
	}
	log := filepath.Join(dir, "log")
	cmd := exec.Command("bash", append([]string{"scripts/owner/replace-node-pinned-sessions-claims.sh"}, args...)...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "KUBECTL_LOG="+log)
	b, err := cmd.CombinedOutput()
	if data, rerr := os.ReadFile(log); rerr == nil {
		deleted = strings.Split(strings.TrimSpace(string(data)), "\n")
	}
	return string(b), deleted, err
}

// TestReplaceNodePinnedClaimsDeletesOnlyTheRightClaims: with -y it deletes
// the unmounted session claims on a local-path class and nothing else.
func TestReplaceNodePinnedClaimsDeletesOnlyTheRightClaims(t *testing.T) {
	out, deleted, err := runReplaceScript(t, "some-ns", "-y")
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	want := []string{
		"-n some-ns delete pvc project-00000000-0000-4000-8000-000000000001-sessions --wait=false",
		"-n some-ns delete pvc session-00000000-0000-4000-8000-000000000004-repos --wait=false",
	}
	if strings.Join(deleted, "\n") != strings.Join(want, "\n") {
		t.Errorf("deleted %q, want %q\n%s", deleted, want, out)
	}
	if !strings.Contains(out, "skip (mounted by a pod): project-00000000-0000-4000-8000-000000000002-sessions") {
		t.Errorf("the mounted claim is not reported as skipped:\n%s", out)
	}
}

// TestReplaceNodePinnedClaimsNeedsConfirmation: with no terminal and no -y it
// deletes nothing, says how to rerun and exits nonzero.
func TestReplaceNodePinnedClaimsNeedsConfirmation(t *testing.T) {
	out, deleted, err := runReplaceScript(t)
	if err == nil {
		t.Fatalf("script succeeded without -y or a terminal:\n%s", out)
	}
	if len(deleted) != 0 {
		t.Errorf("deleted %q without confirmation", deleted)
	}
	if !strings.Contains(out, "Rerun with -y") || !strings.Contains(out, "huddle-go-prod-agents") {
		t.Errorf("no rerun hint naming the default namespace:\n%s", out)
	}
}
