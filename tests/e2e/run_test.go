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
	_, rest, found := strings.Cut(string(script), `staged_digest=$(vm_check staged "$TEST_PKG" <<'EOF'`+"\n")
	block, _, closed := strings.Cut(rest, "\nEOF\n")
	if !found || !closed {
		t.Fatal("run.sh: staged verification block not found")
	}

	// The built image and the staged deployment disagree on the digest.
	out, code := runScript(t, map[string]string{
		"remora": `if [ "$1" = list ]; then echo htop; else echo localhost/remora:latest; fi`,
		"podman": `echo sha256:built`,
		"bootc":  `echo '{"status":"stub-bootc-status"}'`,
		"jq":     `input=$(cat); if [ "$1" = -r ]; then echo sha256:staged; fi`,
	}, "vm_check staged htop <<'EOF'\n"+block+"\nEOF\n")
	if code == 0 {
		t.Fatal("verification passed although the digests differ")
	}
	for _, want := range []string{
		`test "$local_digest" = "$staged_digest"`,
		"sha256:built",
		"sha256:staged",
		"stub-bootc-status",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not mention %q:\n%s", want, out)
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
		"staged": block(`staged_digest=$(vm_check staged "$TEST_PKG" <<'EOF'`, "EOF\n"),
		// Stop before the checks that need the booted VM itself.
		"booted": block(`vm_check booted "$TEST_PKG" "$staged_digest" "$base_before_reboot" <<'EOF'`, "rpm -q"),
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
				"cat":    `echo base@old`,
			} {
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+stub+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.Command("bash", "-s", "--", "htop", "sha256:built", "base@old")
			cmd.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			cmd.Stdin = strings.NewReader("set -euo pipefail\n" + body)
			out, err := cmd.CombinedOutput()
			if (err == nil) != ok {
				t.Errorf("%s ref %q: err = %v, want pass = %v\n%s", state, ref, err, ok, out)
			}
		}
	}
}

// heredoc returns the lines of run.sh between the line start and the line end.
func heredoc(t *testing.T, start, end string) string {
	t.Helper()
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(script), start+"\n")
	body, _, closed := strings.Cut(rest, "\n"+end)
	if !found || !closed {
		t.Fatalf("run.sh: block %q not found", start)
	}
	return body
}

// is-enabled exits 1 for a disabled unit. That status is expected inside a
// passing check, so the ERR trap must not record it.
func TestExpectedStatusInSubstitutionIsNotAFailure(t *testing.T) {
	stubs := map[string]string{
		"remora":    `echo "$1" >"$WORK_DIR/timer"`,
		"systemctl": `if [ "$(cat "$WORK_DIR/timer")" = enable ]; then echo enabled; else echo disabled; exit 1; fi`,
	}
	timer := heredoc(t, `vm_check timer-lifecycle <<'EOF'`, "EOF\n")
	for name, body := range map[string]string{
		"timer-lifecycle": "vm_check timer-lifecycle <<'EOF'\n" + timer + "\nEOF\n",
		// The staged block sets its own trap, which must behave the same.
		"staged": "vm_check staged <<'EOF'\nset -euo pipefail\n" +
			heredoc(t, `# Every check below is silent, so say which one failed and what it saw.`, "# Capture first") +
			"\ntest \"$(echo ok; false)\" = ok\nEOF\n",
	} {
		out, code := runScript(t, stubs, body+`test ! -e "$FAILURE_FILE"`+"\n")
		if code != 0 || strings.Contains(out, "FAILED") || strings.Contains(out, "failed:") {
			t.Errorf("%s: exit %d, want a silent pass:\n%s", name, code, out)
		}
	}

	// A substitution that really fails the check is still recorded, once.
	out, code := runScript(t, nil, "vm_check real <<'EOF'\nset -euo pipefail\nx=$(false)\nEOF\n")
	if code == 0 || strings.Count(out, "[e2e FAILED] block real: line 2: x=$(false)") != 1 {
		t.Errorf("exit %d, want one report of the failed assignment:\n%s", code, out)
	}
}

// The boot-time rebuild stages a new image if the upstream base moved since the
// install. Only then may a deployment be staged after the reboot.
func TestMovedBaseAllowsStagedDeployment(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	blocks := map[string]string{
		"booted": "vm_check booted htop sha256:built base@old <<'EOF'\n" +
			heredoc(t, `vm_check booted "$TEST_PKG" "$staged_digest" "$base_before_reboot" <<'EOF'`, "rpm -q"),
		"no-op-rebuild": "vm_check no-op-rebuild base@old <<'EOF'\n" +
			heredoc(t, `vm_check no-op-rebuild "$base_before_reboot" <<'EOF'`, "EOF\n"),
	}
	for name, block := range blocks {
		for _, tc := range []struct {
			base, staged string
			ok           bool
		}{
			{"base@old", "null", true},
			{"base@old", "{}", false},
			{"base@new", "{}", true},
		} {
			out, code := runScript(t, map[string]string{
				"cat":    `if [ "$1" = /etc/remora/base ]; then echo ` + tc.base + `; else exec /bin/cat "$@"; fi`,
				"remora": `:`,
				"podman": `echo sha256:built`,
				"bootc": `echo '{"status":{"staged":` + tc.staged + `,"booted":{"image":{"image":` +
					`{"image":"localhost/remora:latest@sha256:built","transport":"containers-storage"},` +
					`"imageDigest":"sha256:built"}}}}'`,
			}, block+"\nEOF\n")
			if (code == 0) != tc.ok {
				t.Errorf("%s with %s, staged %s: exit %d, want pass = %v\n%s", name, tc.base, tc.staged, code, tc.ok, out)
			}
		}
	}
}

// An automounted ESP over /boot can keep a staged deployment from being applied
// at shutdown, so the installed image must mask it.
func TestBaseImageMasksBootAutomount(t *testing.T) {
	out, code := runScript(t, map[string]string{"sudo": `:`}, `pull_with_retries() { :; }
prepare_base_image
cat "$WORK_DIR/Containerfile.e2e-base"
`)
	// Join continued lines, as the image build does.
	joined := strings.ReplaceAll(out, "\\\n", "")
	for _, line := range strings.Split(joined, "\n") {
		if strings.HasPrefix(line, "RUN ") && strings.Contains(line, "systemctl mask boot.automount") {
			return
		}
	}
	t.Errorf("exit %d, no RUN instruction masks boot.automount:\n%s", code, out)
}

// The first boot runs remora from the documented install path.
func TestBaseImageInstallsRemora(t *testing.T) {
	out, code := runScript(t, map[string]string{"sudo": `:`}, `pull_with_retries() { :; }
prepare_base_image
cat "$WORK_DIR/Containerfile.e2e-base"
`)
	for _, want := range []string{
		// /usr/local may link into /var, where the target may not exist yet.
		`mkdir -p "$(readlink -m /usr/local/bin)"`,
		"install -m 0755 /tmp/remora /usr/local/bin/remora",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("exit %d, Containerfile lacks %q:\n%s", code, want, out)
		}
	}
	if strings.Contains(out, "/usr/bin/remora") {
		t.Errorf("Containerfile puts remora in the image's /usr:\n%s", out)
	}
}

// /usr/local is part of a bootc image, and the layered image is built from the
// upstream base, which has no remora. The overlay has to carry the binary, or
// remora-build.service cannot run it after the reboot.
func TestOverlayCarriesRemoraIntoLayeredImage(t *testing.T) {
	block := heredoc(t, `vm_check init "$BASE_IMAGE" <<'EOF'`, "EOF\n")
	want := "install -D -m 0755 /usr/local/bin/remora /etc/remora/system_files/usr/local/bin/remora\n"
	if !strings.Contains(block, want) {
		t.Errorf("init block lacks %q:\n%s", want, block)
	}
}

// runScript sources run.sh without its final main call, replaces the SSH link
// with a local shell, puts the stubs first on PATH and runs body. It returns the
// combined output and the exit status, including what the EXIT trap printed.
func runScript(t *testing.T, stubs map[string]string, body string) (string, int) {
	t.Helper()
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	lib, found := strings.CutSuffix(string(script), "\nmain \"$@\"\n")
	if !found {
		t.Fatal(`run.sh: final main "$@" not found`)
	}
	dir := t.TempDir()
	for name, stub := range stubs {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+stub+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-s")
	cmd.Env = append(os.Environ(),
		"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
		"WORK_DIR="+dir, "KEEP_WORK_DIR=1", "FAILURE_FILE="+filepath.Join(dir, "failed"),
		// CI sets it; a test that wants annotations sets it in body.
		"GITHUB_ACTIONS=")
	cmd.Stdin = strings.NewReader(lib + `
vm_ssh() { bash -c "$*"; }
kill() { :; }
wait() { :; }
` + body)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

// The booted and no-op blocks run silent checks too, so they trace them.
func TestBlocksAfterRebootAreTraced(t *testing.T) {
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, start := range []string{
		`vm_check booted "$TEST_PKG" "$staged_digest" "$base_before_reboot" <<'EOF'`,
		`vm_check no-op-rebuild "$base_before_reboot" <<'EOF'`,
	} {
		if !strings.Contains(string(script), start+"\nset -euxo pipefail\n") {
			t.Errorf("block %q does not trace its commands", start)
		}
	}
}

// The boot-time remora-build.service can still be running when SSH comes back.
func TestBootWaitRejectsUnfinishedBuild(t *testing.T) {
	for state, ok := range map[string]bool{
		"active": true, "inactive": true, "failed": false, "activating": false,
	} {
		out, code := runScript(t, map[string]string{
			// A degraded system makes is-system-running exit non-zero.
			"systemctl": `if [ "$1" = is-active ]; then echo ` + state + `; else echo waited "$@"; exit 1; fi`,
		}, "wait_for_boot_build\n")
		if (code == 0) != ok {
			t.Errorf("state %s: exit %d, want pass = %v\n%s", state, code, ok, out)
		}
		if !strings.Contains(out, "waited is-system-running --wait") {
			t.Errorf("state %s: did not wait for boot to finish:\n%s", state, out)
		}
		if msg := "remora-build.service is " + state + " after boot"; strings.Contains(out, msg) == ok {
			t.Errorf("state %s: output mentions %q = %v\n%s", state, msg, !ok, out)
		}
	}

	// A boot that never finishes leaves the service queued, hence "inactive".
	out, code := runScript(t, map[string]string{
		"timeout":   `exit 124`,
		"systemctl": `echo inactive`,
	}, "wait_for_boot_build\n")
	if code == 0 || !strings.Contains(out, "boot did not finish within 900s") {
		t.Errorf("boot wait timeout: exit %d, want a reported failure:\n%s", code, out)
	}

	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	wait := strings.Index(string(script), "\n    wait_for_boot_build\n")
	booted := strings.Index(string(script), "vm_check booted ")
	if wait < 0 || booted < 0 || wait > booted {
		t.Error("run.sh does not wait for boot before the booted-deployment checks")
	}
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

// The job log is read from its end, so the failed check has to be there, after
// short diagnostics taken while the VM is still up.
func TestFailureReasonEndsTheLog(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	stubs := map[string]string{
		"journalctl": `echo "journal $*"; printf '%0400d\n' 0`,
		"bootc": `echo '{"status":{"staged":null,"booted":{"image":{"image":{"image":"ref-b"},` +
			`"imageDigest":"sha256:b"}},"rollback":{"image":{"image":{"image":"ref-r"},"imageDigest":"sha256:r"}}}}}'`,
		"podman": `echo sha256:local`,
		// A masked unit makes is-enabled exit non-zero.
		"findmnt":   `echo "findmnt $*"; printf '%0400d\n' 0`,
		"systemctl": `echo "systemctl $*"; printf '%0400d\n' 0; exit 1`,
	}
	out, code := runScript(t, stubs, `QEMU_PID=1
vm_check booted <<'EOF'
set -euo pipefail
true
test one = two
EOF
`)
	if code != 1 {
		t.Errorf("exit = %d, want 1\n%s", code, out)
	}
	want := "[e2e FAILED] block booted: line 3: test one = two"
	if got := lastLine(out); got != want {
		t.Errorf("last line = %q, want %q\n%s", got, want, out)
	}
	rest := out
	for _, part := range []string{
		"journal -b -u remora-build.service --no-pager -n 40",
		"staged: none",
		"booted: ref-b sha256:b",
		"rollback: ref-r sha256:r",
		"localhost/remora:latest: sha256:local",
		// The mount layout, which the shutdown failure below depends on.
		"findmnt -R /boot",
		"systemctl is-enabled boot.automount",
		// Why a deployment staged before the reboot was not applied.
		"journal -b -1 -u ostree-finalize-staged.service --no-pager -n 20",
		"Stopping QEMU",
		want,
	} {
		_, after, found := strings.Cut(rest, part)
		if !found {
			t.Fatalf("output lacks %q, or has it out of order:\n%s", part, out)
		}
		rest = after
	}
	if strings.Contains(out, strings.Repeat("0", 251)) {
		t.Errorf("diagnostic lines are not cut to 250 columns:\n%s", out)
	}

	// With no failed VM check, and with every diagnostic failing, the log ends
	// with the last host step and the exit status is unchanged.
	broken := map[string]string{"journalctl": "exit 1", "bootc": "exit 1", "podman": "exit 1", "jq": "exit 1", "findmnt": "exit 1", "systemctl": "exit 1"}
	out, code = runScript(t, broken, "QEMU_PID=1\nstep 'Doing a host step...'\nexit 7\n")
	if code != 7 {
		t.Errorf("exit = %d, want 7\n%s", code, out)
	}
	if got, want := lastLine(out), "[e2e FAILED] during host step: Doing a host step..."; got != want {
		t.Errorf("last line = %q, want %q\n%s", got, want, out)
	}

	out, code = runScript(t, stubs, "QEMU_PID=1\nexit 0\n")
	if code != 0 || strings.Contains(out, "journal") || strings.Contains(out, "FAILED") {
		t.Errorf("successful run: exit %d, output:\n%s", code, out)
	}
}

// The check run shows error annotations, so on GitHub Actions the reason has to
// be one, with the characters that the runner reads as its own escaped.
func TestFailureReasonIsAnnotatedOnGitHubActions(t *testing.T) {
	// The step holds a literal %, CR and LF.
	const body = "step $'at 100%\\r\\nof %0A'\nexit 7\n"
	for env, want := range map[string]string{
		"export GITHUB_ACTIONS=true\n": "::error::[e2e FAILED] during host step: at 100%25%0D%0Aof %250A\n",
		"unset GITHUB_ACTIONS\n":       "\n[e2e FAILED] during host step: at 100%\r\nof %0A\n",
	} {
		out, code := runScript(t, nil, env+body)
		if code != 7 {
			t.Errorf("%q: exit = %d, want 7\n%s", env, code, out)
		}
		if !strings.HasSuffix(out, want) {
			t.Errorf("%q: output does not end with %q:\n%q", env, want, out)
		}
		if annotated := strings.Contains(out, "::error::"); annotated != strings.HasPrefix(want, "::error::") {
			t.Errorf("%q: annotated = %v:\n%q", env, annotated, out)
		}
	}

	out, code := runScript(t, nil, "export GITHUB_ACTIONS=true\nexit 0\n")
	if code != 0 || strings.Contains(out, "::error::") {
		t.Errorf("successful run: exit %d, output:\n%s", code, out)
	}
}
