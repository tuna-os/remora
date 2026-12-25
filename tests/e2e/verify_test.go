package e2e

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The image names bootc can report. remora switches to the digest-pinned one.
const (
	bareImage   = "localhost/remora:latest"
	pinnedImage = bareImage + "@sha256:staged"
)

// noisyStubs stand in for the VM's tools. Each prints far more than the dump
// may keep.
var noisyStubs = map[string]string{
	"remora": `case "$1" in list) echo htop ;; status) echo localhost/remora:latest ;; esac; seq 1000`,
	"bootc": `d="{\"image\":{\"image\":{\"image\":\"$IMAGE\",\"transport\":\"containers-storage\"},\"imageDigest\":\"sha256:staged\"}}"
s=$d; [ -z "$BOOTED_ONLY" ] || s=null
echo "{\"status\":{\"staged\":$s,\"booted\":$d}}"`,
	"podman":    `echo "$LOCAL_DIGEST"`,
	"rpm":       `seq 1000; exit 1`,
	"findmnt":   `seq 1000; exit 1`,
	"systemctl": `seq 1000; exit 3`,
	"journalctl": `echo "journalctl $*"; seq 1000
printf 'switching to ref-%s\n' 1 2 3 4 5 6 7 8 9
echo "end of journalctl $*"`,
}

// runVerify runs one of run.sh's verification functions, with vm_ssh running
// its command here against noisyStubs instead of in a VM.
func runVerify(t *testing.T, localDigest, call string, env ...string) (stdout, stderr string, err error) {
	t.Helper()
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	lib, found := strings.CutSuffix(string(script), "\nmain \"$@\"\n")
	if !found {
		t.Fatal(`run.sh must end with main "$@"`)
	}
	dir := t.TempDir()
	for name, body := range noisyStubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// A file, not bash -c: run.sh reads BASH_SOURCE.
	harness := filepath.Join(dir, "harness.sh")
	if err := os.WriteFile(harness, []byte(lib+"\nvm_ssh() { \"$@\"; }\n"+call+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", harness)
	cmd.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"WORK_DIR="+dir, "KEEP_WORK_DIR=1", "LOCAL_DIGEST="+localDigest,
		"IMAGE="+pinnedImage, "BOOTED_ONLY=",
		// Off unless a test asks, so that CI sees the same output as here.
		"GITHUB_ACTIONS=false")
	cmd.Env = append(cmd.Env, env...)
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func checkDump(t *testing.T, stderr string, err error, failed string, want ...string) {
	t.Helper()
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("want a failing exit status, got %v\n%s", err, stderr)
	}
	for _, s := range append(want, "rpm -q ostree bootc", "remora list", "remora status",
		"bootc status", `"staged":`, `"booted":`, "localhost/remora:latest digest", "findmnt /boot",
		"systemctl status boot.mount boot.automount ostree-finalize-staged.service",
		"end of journalctl --no-pager -n 40 -u remora-build.service") {
		if !strings.Contains(stderr, s) {
			t.Errorf("dump lacks %q", s)
		}
	}
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	if len(lines) > 150 {
		t.Errorf("dump is %d lines, want at most 150", len(lines))
	}
	// Only the end of the log is sure to be reported: the failed command, then
	// the status and remora's last decisions.
	tail := strings.Join(lines[max(0, len(lines)-20):], "\n")
	cmdAt := strings.LastIndex(tail, "check failed: line ")
	stagedAt := strings.LastIndex(tail, "\nstaged: ")
	if cmdAt < 0 || stagedAt < cmdAt || !strings.Contains(tail[cmdAt:stagedAt], failed) {
		t.Fatalf("dump must end with the failed command %q and then the status, ends with:\n%s", failed, tail)
	}
	summary := strings.Split(tail[stagedAt+1:], "\n")
	// A check that found a deployment staged compares the images after it.
	if i := slices.Index(summary, "--- no-op rebuild diagnostics"); i >= 0 {
		summary = summary[:i]
	}
	for len(summary) > 0 && strings.HasPrefix(summary[len(summary)-1], "[e2e ") {
		summary = summary[:len(summary)-1]
	}
	status := `{"image":"` + pinnedImage + `","transport":"containers-storage","imageDigest":"sha256:staged"}`
	if len(summary) > 10 || summary[1] != "booted: "+status || summary[len(summary)-1] != "switching to ref-9" {
		t.Errorf("want at most 10 lines of status and journal, got:\n%s", strings.Join(summary, "\n"))
	}
}

func TestVerifyStagedPrintsOnlyTheDigest(t *testing.T) {
	stdout, stderr, err := runVerify(t, "sha256:staged", "verify_staged htop")
	if err != nil || stdout != "sha256:staged" {
		t.Errorf("stdout = %q, err = %v, want the staged digest\n%s", stdout, err, stderr)
	}
}

func TestVerifyStagedFailureIsReadable(t *testing.T) {
	// As run.sh calls it, so that stdout is captured.
	stdout, stderr, err := runVerify(t, "sha256:other", `digest=$(verify_staged htop); echo "passed: $digest"`)
	if stdout != "" {
		t.Errorf("stdout = %q, want none", stdout)
	}
	checkDump(t, stderr, err, `test "$local_digest" = "$staged_digest"`)
}

func TestVerifyBootedFailureIsReadable(t *testing.T) {
	_, stderr, err := runVerify(t, "sha256:staged", "verify_booted htop sha256:staged")
	// The stubbed bootc still reports a staged deployment.
	checkDump(t, stderr, err, "jq -e",
		"end of journalctl --no-pager -n 20 -b -1 -u ostree-finalize-staged.service")
}

func TestVerifyImageName(t *testing.T) {
	for name, tc := range map[string]struct {
		image string
		want  bool
	}{
		"digest-pinned":    {pinnedImage, true},
		"bare tag":         {bareImage, true},
		"other image":      {"localhost/other:latest", false},
		"mismatched @hash": {bareImage + "@sha256:other", false},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := runVerify(t, "sha256:staged", "verify_staged htop", "IMAGE="+tc.image)
			if (err == nil) != tc.want {
				t.Errorf("verify_staged passed = %v, want %v\n%s", err == nil, tc.want, stderr)
			}
			// rpm fails in the stubs, so reaching it means the status passed.
			_, stderr, _ = runVerify(t, "sha256:staged", "verify_booted htop sha256:staged",
				"IMAGE="+tc.image, "BOOTED_ONLY=1")
			if got := strings.Contains(stderr, `: rpm -q "$pkg"`); got != tc.want {
				t.Errorf("verify_booted status passed = %v, want %v\n%s", got, tc.want, stderr)
			}
		})
	}
}
