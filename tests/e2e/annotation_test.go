package e2e

import (
	"os"
	"strings"
	"testing"
)

const inActions = "GITHUB_ACTIONS=true"

// annotation returns the one error annotation in stderr, unescaped.
func annotation(t *testing.T, stderr string) string {
	t.Helper()
	const prefix = "::error title=e2e::"
	var found []string
	for line := range strings.SplitSeq(stderr, "\n") {
		if msg, ok := strings.CutPrefix(line, prefix); ok {
			found = append(found, msg)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want one annotation, got %d:\n%s", len(found), stderr)
	}
	if len(found[0]) > 3500 {
		t.Errorf("annotation is %d bytes, want at most 3500", len(found[0]))
	}
	return strings.NewReplacer("%0A", "\n", "%0D", "\r", "%25", "%").Replace(found[0])
}

func wantAll(t *testing.T, msg string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(msg, s) {
			t.Errorf("annotation lacks %q:\n%s", s, msg)
		}
	}
}

func TestFailedCheckIsAnnotatedOnce(t *testing.T) {
	// As run.sh calls it: die runs in a subshell, then set -e ends the script.
	stdout, stderr, err := runVerify(t, "sha256:other", `digest=$(verify_staged htop); echo "passed: $digest"`, inActions)
	if err == nil || stdout != "" {
		t.Fatalf("err = %v, stdout = %q, want a failure and no output", err, stdout)
	}
	msg := annotation(t, stderr)
	wantAll(t, msg, "staged deployment verification failed\ncheck failed: line ",
		`test "$local_digest" = "$staged_digest"`, "\nstaged: {", "\nbooted: {", "switching to ref-9",
		"end of journalctl --no-pager -o cat -b -1 -u ostree-finalize-staged.service",
		"end of journalctl --no-pager -o cat -b 0 -u ostree-finalize-staged.service")
}

func TestPassingRunHasNoAnnotation(t *testing.T) {
	_, stderr, err := runVerify(t, "sha256:staged", "verify_staged htop", inActions)
	if err != nil || strings.Contains(stderr, "::error") {
		t.Errorf("err = %v, want a pass without annotation:\n%s", err, stderr)
	}
}

func TestHostFailuresAreAnnotated(t *testing.T) {
	for name, tc := range map[string]struct {
		call string
		want []string
	}{
		"set -e": {
			`f() { step "Building the thing..."; false --flag; }; f`,
			[]string{"step: Building the thing...", "false --flag"},
		},
		"die": {`die "failed to pull 100% of it"`, []string{"failed to pull 100% of it"}},
		"key material": {
			`die "boom
ssh-ed25519 AAAAsecret root@vm
-----BEGIN OPENSSH PRIVATE KEY-----"`,
			[]string{"boom"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := runVerify(t, "", tc.call, inActions)
			if err == nil {
				t.Fatal("want a failure")
			}
			msg := annotation(t, stderr)
			wantAll(t, msg, tc.want...)
			if strings.Contains(msg, "secret") || strings.Contains(msg, "PRIVATE KEY") {
				t.Errorf("annotation holds key material:\n%s", msg)
			}
		})
	}
}

func TestTimeoutIsAnnotated(t *testing.T) {
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Skip("no boot_id")
	}
	wait := `QEMU_PID=$$; SSH_TIMEOUT_SEC=0; printf '\033[0;31mKernel panic\033[0m\r\n' >"$WORK_DIR/qemu.log"
trap - EXIT; wait_for_ssh reboot ` + strings.TrimSpace(string(bootID))

	t.Run("SSH answers", func(t *testing.T) {
		_, stderr, _ := runVerify(t, "sha256:staged", wait, inActions)
		wantAll(t, annotation(t, stderr), "timed out waiting for reboot", "\nstaged: {")
	})
	t.Run("SSH is down", func(t *testing.T) {
		_, stderr, _ := runVerify(t, "sha256:staged", "vm_ssh() { return 255; }\n"+wait, inActions)
		msg := annotation(t, stderr)
		wantAll(t, msg, "timed out waiting for reboot", "\nKernel panic")
		if strings.ContainsAny(msg, "\x1b\r") {
			t.Errorf("annotation holds escape codes: %q", msg)
		}
	})
}
