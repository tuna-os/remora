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
// passing check, so the ERR trap must not report it.
func TestExpectedStatusInSubstitutionIsNotAFailure(t *testing.T) {
	stubs := map[string]string{
		"remora":    `echo "$1" >"$WORK_DIR/timer"`,
		"systemctl": `if [ "$(cat "$WORK_DIR/timer")" = enable ]; then echo enabled; else echo disabled; exit 1; fi`,
	}
	timer := heredoc(t, `vm_check "timer lifecycle check" previous-boot <<'EOF'`, "EOF\n")
	out, code := runScript(t, stubs, "vm_check timer '' <<'EOF'\n"+timer+"\nEOF\n")
	if code != 0 || strings.Contains(out, "failed") {
		t.Errorf("exit %d, want a silent pass:\n%s", code, out)
	}

	// A substitution that really fails the check is still reported, once.
	out, code = runScript(t, nil, "vm_diagnostics() { :; }\nvm_summary() { :; }\nbuild_error_block() { :; }\n"+
		"vm_annotation_state() { :; }\nvm_check real '' <<'EOF'\nx=$(false)\nEOF\n")
	if code == 0 || lastLine(out) != "[e2e FAILED] real failed (line 1: x=$(false))" {
		t.Errorf("exit %d, want the failed assignment last:\n%s", code, out)
	}
}

// The boot-time rebuild stages a new image if the upstream base moved since the
// install. Only then may a deployment be staged after the reboot, or the booted
// digest be missing from the rebuilt image.
func TestMovedBaseAllowsStagedDeployment(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	// Stop before the checks that need the booted VM itself.
	booted := heredoc(t, `vm_check "booted deployment verification" previous-boot "$1" "$2" "${3:-}" <<'EOF'`, "rpm -q")
	noop := heredoc(t, `vm_check "no-op rebuild check" previous-boot "$CONTEXT_DIR" "${1:-}" <<'EOF'`, "EOF\n")
	for _, tc := range []struct {
		base, staged, local string
		ok                  bool
	}{
		{"base@old", "null", "sha256:built", true},
		{"base@old", "{}", "sha256:built", false},
		{"base@new", "{}", "sha256:new", true},
	} {
		for name, call := range map[string]string{
			"booted": "bash -s -- htop sha256:built base@old <<'EOF'\nset -euo pipefail\n" + booted,
			"no-op":  "bash -s -- /etc/remora base@old <<'EOF'\nset -euo pipefail\n" + noop,
		} {
			out, code := runScript(t, map[string]string{
				"cat":    `if [ "$1" = /etc/remora/base ]; then echo ` + tc.base + `; else exec /bin/cat "$@"; fi`,
				"remora": `:`,
				"podman": `case "$*" in
*Id*) echo id ;;
"image inspect"*) echo '[{"Digest":"` + tc.local + `"}]' ;;
*) echo ` + tc.local + ` ;;
esac`,
				"bootc": `echo '{"status":{"staged":` + tc.staged + `,"booted":{"image":{"image":` +
					`{"image":"localhost/remora:latest@sha256:built","transport":"containers-storage"},` +
					`"imageDigest":"sha256:built"}}}}'`,
			}, call+"\nEOF\n")
			if (code == 0) != tc.ok {
				t.Errorf("%s with %s, staged %s: exit %d, want pass = %v\n%s", name, tc.base, tc.staged, code, tc.ok, out)
			}
		}
	}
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

// Without this mask, ostree before 2026.7 can fail to finalize a staged
// deployment on the e2e disk, which has no separate /boot partition
// (https://github.com/bootc-dev/bootc/issues/2402).
func TestBaseImageMasksBootAutomount(t *testing.T) {
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	mask := regexp.MustCompile(`(?m)^\s*systemctl mask\b.*\sboot\.automount\b`)
	if !mask.Match(script) {
		t.Error("run.sh: the e2e base image must run `systemctl mask ... boot.automount`")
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

// The boot-time remora-build.service can still be running when SSH comes back.
func TestBootWaitRejectsUnfinishedBuild(t *testing.T) {
	for state, ok := range map[string]bool{
		"active": true, "inactive": true, "failed": false, "activating": false,
	} {
		out, code := runScript(t, map[string]string{
			// A degraded system makes is-system-running exit non-zero.
			"systemctl": `if [ "$1" = is-active ]; then echo ` + state + `; else echo waited "$@"; exit 1; fi`,
		}, quietReport+"wait_for_boot_build\n")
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
	}, quietReport+"wait_for_boot_build\n")
	if code == 0 || !strings.Contains(out, "boot did not finish within 900s") {
		t.Errorf("boot wait timeout: exit %d, want a reported failure:\n%s", code, out)
	}

	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	wait := strings.Index(string(script), "\n    wait_for_boot_build\n")
	booted := strings.Index(string(script), "\n    verify_booted \"")
	if wait < 0 || booted < 0 || wait > booted {
		t.Error("run.sh does not wait for boot before the booted-deployment checks")
	}
}

// quietReport stubs out the parts of a failed check's report that are tested
// on their own.
const quietReport = `vm_diagnostics() { :; }
vm_summary() { :; }
build_error_block() { :; }
vm_annotation_state() { :; }
`

func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

// The job log is read from its end, so the reason has to be there, after the
// diagnostics and the cleanup steps.
func TestFailureReasonEndsTheLog(t *testing.T) {
	for name, tc := range map[string]struct {
		body, want string
		code       int
	}{
		"failed check": {quietReport + "vm_check booted '' <<'EOF'\ntrue\ntest one = two\nEOF\n",
			"[e2e FAILED] booted failed (line 2: test one = two)", 1},
		"failed check in a substitution": {quietReport + "x=$(vm_check staged '' <<'EOF'\nfalse\nEOF\n)\n",
			"[e2e FAILED] staged failed (line 1: false)", 1},
		"die":    {"die 'no firmware'\n", "[e2e FAILED] no firmware", 1},
		"set -e": {"step 'Doing a host step...'\nf() { return 7; }\nf\n", "[e2e FAILED] exit status 7 in step: Doing a host step... line ", 7},
	} {
		out, code := runScript(t, nil, "QEMU_PID=1\n"+tc.body)
		if code != tc.code {
			t.Errorf("%s: exit = %d, want %d\n%s", name, code, tc.code, out)
		}
		if got := lastLine(out); !strings.HasPrefix(got, tc.want) || !strings.Contains(out, "Stopping QEMU") {
			t.Errorf("%s: last line = %q, want %q\n%s", name, got, tc.want, out)
		}
	}

	out, code := runScript(t, nil, "QEMU_PID=1\nexit 0\n")
	if code != 0 || strings.Contains(out, "FAILED") {
		t.Errorf("successful run: exit %d, output:\n%s", code, out)
	}
}

// The check run shows error annotations, so on GitHub Actions the reason has to
// be one, with the characters that the runner reads as its own escaped.
func TestFailureReasonIsAnnotatedOnGitHubActions(t *testing.T) {
	// The reason holds a literal %, CR and LF.
	const body = "die $'at 100%\\r\\nof %0A'\n"
	for env, want := range map[string]string{
		"export GITHUB_ACTIONS=true\n": "::error title=e2e::at 100%25%0D%0Aof %250A\n",
		"unset GITHUB_ACTIONS\n":       "\n[e2e FAILED] at 100%\r of %0A\n",
	} {
		out, code := runScript(t, nil, env+body)
		if code != 1 {
			t.Errorf("%q: exit = %d, want 1\n%s", env, code, out)
		}
		if !strings.Contains(out, want) {
			t.Errorf("%q: output lacks %q:\n%q", env, want, out)
		}
		if annotated := strings.Contains(out, "::error"); annotated != strings.HasPrefix(want, "::error") {
			t.Errorf("%q: annotated = %v:\n%q", env, annotated, out)
		}
	}
}
