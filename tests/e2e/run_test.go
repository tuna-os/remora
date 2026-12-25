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

// jqImageCheck matches a jq program in run.sh that asserts a deployment's image.
var jqImageCheck = regexp.MustCompile(`jq -e (?:--arg d "\$expected_digest" )?'([^']*\.image\.image\.image [^']*)'`)

// remora switches to tag@digest, so that is the image reference bootc reports.
func TestImageChecksAcceptDigestPinnedReference(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	checks := jqImageCheck.FindAllStringSubmatch(string(script), -1)
	if len(checks) != 2 {
		t.Fatalf("found %d image checks in run.sh, want the staged and booted ones", len(checks))
	}
	const deployment = `{"image":{"image":{"image":"localhost/remora:latest@sha256:abc","transport":"containers-storage"},"imageDigest":"sha256:abc"}}`
	for i, slot := range []string{"staged", "booted"} {
		cmd := exec.Command("jq", "-e", "--arg", "d", "sha256:abc", checks[i][1])
		cmd.Stdin = strings.NewReader(`{"status":{"` + slot + `":` + deployment + `}}`)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s check rejects a digest-pinned reference: %v: %s", slot, err, out)
		}
	}
}
