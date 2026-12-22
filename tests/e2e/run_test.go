package e2e

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// run.sh runs under `set -o pipefail`. `grep -q` exits at its first match, so
// a command piped into it can die of SIGPIPE and fail a passing assertion.
func TestRunScriptDoesNotPipeIntoQuietGrep(t *testing.T) {
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	quietGrep := regexp.MustCompile(`\|\s*grep\s+-[a-zA-Z]*q`)
	for i, line := range strings.Split(string(script), "\n") {
		if quietGrep.MatchString(line) {
			t.Errorf("run.sh:%d: capture the output and match it with a here-string instead: %s", i+1, line)
		}
	}
}
