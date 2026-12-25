package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// quietGrepPipe matches a pipe into a quiet grep, in any spelling of the flag.
// It does not match `|| grep -q ... file`, which reads no pipe.
var quietGrepPipe = regexp.MustCompile(
	`(?:^|[^|])\|&?\s*[ef]?grep\s(?:[^|;&)]*\s)?(?:-[a-zA-Z0-9]*q|--quiet\b|--silent\b)`)

// `grep -q` exits at its first match, so under `set -o pipefail` a command
// piped into it can die of SIGPIPE and fail a passing assertion. Without
// pipefail, the pipe hides a failure of that command instead.
func TestScriptsDoNotPipeIntoQuietGrep(t *testing.T) {
	workflows, err := filepath.Glob("../../.github/workflows/*.y*ml")
	if err != nil {
		t.Fatal(err)
	}
	if len(workflows) == 0 {
		t.Fatal("found no workflow files")
	}
	for _, path := range append([]string{"run.sh"}, workflows...) {
		script, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(script), "\n") {
			if quietGrepPipe.MatchString(line) {
				t.Errorf("%s:%d: capture the output and match it with a here-string instead: %s", path, i+1, line)
			}
		}
	}
}

func TestQuietGrepPipe(t *testing.T) {
	for line, want := range map[string]bool{
		`remora list | grep -q vim`:               true,
		`remora list | grep -qx vim`:              true,
		`remora list | grep -Eq '^vim$'`:          true,
		`remora list | grep -x -q vim`:            true,
		`remora list |& grep --quiet vim`:         true,
		`remora list | grep --silent vim`:         true,
		`    | grep -F --quiet vim`:               true,
		`grep -q vim <<<"$out"`:                   false,
		`test -e f || grep -q vim g`:              false,
		`remora list | grep -x vim`:               false,
		`test "$(remora list | grep -c v)" -eq 1`: false,
		`tail f | grep --line-buffered -E 'a|b'`:  false,
	} {
		if got := quietGrepPipe.MatchString(line); got != want {
			t.Errorf("match %q = %v, want %v", line, got, want)
		}
	}
}

// A failed check in the staged-deployment block used to end the run with no
// output at all, which left a CI failure with nothing to go on.
func TestStagedVerificationReportsFailedCheck(t *testing.T) {
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(script), `staged_digest=$(vm_ssh bash -s -- "$TEST_PKG" <<'EOF'`+"\n")
	block, _, closed := strings.Cut(rest, "\nEOF\n")
	if !found || !closed {
		t.Fatal("run.sh: staged verification block not found")
	}

	// The built image and the staged deployment disagree on the digest.
	bin := t.TempDir()
	for name, body := range map[string]string{
		"remora": `if [ "$1" = list ]; then echo htop; else echo localhost/remora:latest; fi`,
		"podman": `echo sha256:built`,
		"bootc":  `echo '{"status":"stub-bootc-status"}'`,
		"jq":     `input=$(cat); if [ "$1" = -r ]; then echo sha256:staged; fi`,
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command("bash", "-s", "--", "htop")
	cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cmd.Stdin = strings.NewReader(block)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Run(); err == nil {
		t.Fatal("verification passed although the digests differ")
	}
	for _, want := range []string{
		`test "$local_digest" = "$staged_digest"`,
		"sha256:built",
		"sha256:staged",
		"stub-bootc-status",
	} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr does not mention %q:\n%s", want, stderr.String())
		}
	}
}

// remora switches to tag@digest, never a bare tag, and bootc status reports the
// reference as it was given. Both verification blocks must accept that, and
// reject a reference that does not carry the deployment's own digest.
func TestDeploymentChecksExpectDigestPinnedRef(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	block := func(start, end string) string {
		_, rest, found := strings.Cut(string(script), start+"\n")
		body, _, closed := strings.Cut(rest, "\n"+end)
		if !found || !closed {
			t.Fatalf("run.sh: block %q not found", start)
		}
		return body
	}
	blocks := map[string]string{
		"staged": block(`staged_digest=$(vm_ssh bash -s -- "$TEST_PKG" <<'EOF'`, "EOF\n"),
		// Stop before the checks that need the booted VM itself.
		"booted": block(`vm_ssh bash -s -- "$TEST_PKG" "$staged_digest" <<'EOF'`, "rpm -q"),
	}
	refs := map[string]bool{
		"localhost/remora:latest@sha256:built": true,
		"localhost/remora:latest":              false,
		"localhost/remora:latest@sha256:other": false,
	}

	for state, body := range blocks {
		for ref, ok := range refs {
			status := `{"status":{"staged":null,"` + state + `":{"image":{"image":{"image":"` + ref +
				`","transport":"containers-storage"},"imageDigest":"sha256:built"}}}}`
			bin := t.TempDir()
			for name, stub := range map[string]string{
				"remora": `if [ "$1" = list ]; then echo htop; else echo localhost/remora:latest; fi`,
				"podman": `echo sha256:built`,
				"bootc":  `echo '` + status + `'`,
			} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+stub+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.Command("bash", "-s", "--", "htop", "sha256:built")
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			cmd.Stdin = strings.NewReader("set -euo pipefail\n" + body)
			out, err := cmd.CombinedOutput()
			if (err == nil) != ok {
				t.Errorf("%s ref %q: err = %v, want pass = %v\n%s", state, ref, err, ok, out)
			}
		}
	}
}

// The booted and no-op blocks run silent checks too. A failure there must name
// the check, and show the VM's state while the VM is still up to ask.
func TestFailureAfterRebootIsReported(t *testing.T) {
	data, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	for _, start := range []string{
		`vm_ssh bash -s -- "$TEST_PKG" "$staged_digest" <<'EOF'`,
		"step \"Verifying no-op rebuild invariant on booted host...\"\n    vm_ssh bash <<'EOF'",
	} {
		if !strings.Contains(script, start+"\nset -euxo pipefail\n") {
			t.Errorf("block %q does not trace its commands", start)
		}
	}

	_, rest, found := strings.Cut(script, "\ncleanup() {\n")
	body, _, closed := strings.Cut(rest, "\n}\n")
	if !found || !closed {
		t.Fatal("run.sh: cleanup not found")
	}
	for _, exit := range []string{"0", "1"} {
		cmd := exec.Command("bash", "-s")
		cmd.Stdin = strings.NewReader(`set -euo pipefail
TAIL_PID= BOOT_MNT= MNT_DIR= LOOP_DEV= KEEP_WORK_DIR=1 QEMU_PID=1
step() { :; }
kill() { :; }
wait() { :; }
vm_ssh() { echo "vm ran: $*"; }
cleanup() {
` + body + `
}
trap cleanup EXIT
exit ` + exit + "\n")
		out, _ := cmd.CombinedOutput()
		for _, want := range []string{"bootc status --json", "journalctl -b -u remora-build.service"} {
			if got := strings.Contains(string(out), want); got != (exit == "1") {
				t.Errorf("exit %s: output mentions %q = %v\n%s", exit, want, got, out)
			}
		}
		if code := cmd.ProcessState.ExitCode(); (code == 0) != (exit == "0") {
			t.Errorf("exit %s: script exited %d", exit, code)
		}
	}
}
