package e2e

import (
	"strings"
	"testing"
)

// A failed image build as `journalctl -o cat` shows it: long noise, dnf output,
// podman's error over several lines because the RUN heredoc is part of it, then
// systemd's own lines and more noise.
const buildErrorJournal = `pad=$(printf '%0300d' 0)
for i in $(seq 100); do echo "noise $i $pad"; done
for i in $(seq 20); do echo "[$i/20] htop 100% | 0.0 B/s | 100% 100% 100% $pad"; echo; done
echo 'Transaction failed: Rpm transaction failed.'
printf 'Error: building at STEP "RUN --mount=type=tmpfs,dst=/tmp set -eu\n'
for i in $(seq 40); do echo "heredoc line $i $pad"; done
echo 'rm -rf /run/remora": while running runtime: exit status 1'
echo 'remora-build.service: Main process exited, code=exited, status=125/n/a'
for i in $(seq 100); do echo "later $i $pad"; done`

func stubJournal(t *testing.T, body string) {
	t.Helper()
	old := noisyStubs["journalctl"]
	t.Cleanup(func() { noisyStubs["journalctl"] = old })
	noisyStubs["journalctl"] = body
}

func TestBuildErrorIsReported(t *testing.T) {
	stubJournal(t, buildErrorJournal)
	wait := `QEMU_PID=$$; SSH_TIMEOUT_SEC=0; : >"$WORK_DIR/qemu.log"; trap - EXIT; wait_for_ssh reboot "$(cat /proc/sys/kernel/random/boot_id)"`
	for name, call := range map[string]string{"failed check": "verify_staged htop", "timeout": wait} {
		t.Run(name, func(t *testing.T) {
			_, stderr, err := runVerify(t, "sha256:other", call, inActions)
			if err == nil {
				t.Fatal("want a failure")
			}
			msg := annotation(t, stderr)
			wantAll(t, msg, "--- remora-build.service error\n",
				"Transaction failed: Rpm transaction failed.\n", "while running runtime: exit status 1")
			block := strings.Index(msg, "--- remora-build.service error")
			if state := strings.Index(msg, "\nstaged: "); state >= 0 && state < block {
				t.Errorf("the build error must come before the VM state:\n%s", msg)
			}
			head, _, _ := strings.Cut(msg[max(0, block):], "exit status 1")
			if strings.Contains(head, "later ") {
				t.Errorf("annotation holds lines after the error:\n%s", msg)
			}
			// The job log ends with the same block, then the reason, twice.
			lines := strings.Split(strings.TrimSpace(stderr), "\n")
			tail := strings.Join(lines[max(0, len(lines)-4):], "\n")
			wantAll(t, tail, "Transaction failed", "exit status 1", "[e2e ERROR] ")
		})
	}
}

func TestNoBuildErrorAddsNothing(t *testing.T) {
	_, stderr, _ := runVerify(t, "sha256:other", "verify_staged htop", inActions)
	if strings.Contains(stderr, "remora-build.service error") {
		t.Errorf("want no build error block:\n%s", stderr)
	}
}

func TestBuildErrorDropsKeyMaterial(t *testing.T) {
	stubJournal(t, `echo "ssh-ed25519 AAAAsecret root@vm"
echo 'Error: building at STEP "RUN x": exit status 1'`)
	_, stderr, _ := runVerify(t, "sha256:other", "verify_staged htop", inActions)
	msg := annotation(t, stderr)
	wantAll(t, msg, "exit status 1")
	if strings.Contains(msg, "secret") {
		t.Errorf("annotation holds key material:\n%s", msg)
	}
}
