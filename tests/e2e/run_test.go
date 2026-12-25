package e2e

import (
	"os"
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
