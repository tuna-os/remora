package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The layered image is built from the registry base, not from the e2e base, so
// it only has remora if the overlay carries it. The booted checks and the build
// units run /usr/local/bin/remora, the
// documented install path.
func TestSetupCarriesRemoraIntoLayeredImage(t *testing.T) {
	script, err := os.ReadFile("run.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(script), `step "Initializing /etc/remora`)
	if found {
		_, rest, found = strings.Cut(rest, "<<'EOF'\n")
	}
	setup, _, closed := strings.Cut(rest, "\nEOF\n")
	if !found || !closed {
		t.Fatal("run.sh: setup script not found")
	}

	// Run the VM's setup script against a scratch root.
	root := t.TempDir()
	setup = strings.NewReplacer(
		"/etc/", root+"/etc/",
		" /usr/local/bin/remora", " "+root+"/usr/local/bin/remora",
	).Replace(setup)
	const remora = `#!/bin/sh
[ "$1" = init ] || exit 0
mkdir -p ROOT/etc/containers/systemd ROOT/etc/systemd/system
echo base@sha256:1 > ROOT/etc/remora/base
echo FROM base@sha256:1 > ROOT/etc/remora/Containerfile
touch ROOT/etc/containers/systemd/remora.build ROOT/etc/systemd/system/remora-build.timer
`
	bin := filepath.Join(root, "usr/local/bin/remora")
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bin, []byte(strings.ReplaceAll(remora, "ROOT", root)), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-s", "--", "base")
	cmd.Stdin = strings.NewReader(setup)
	cmd.Env = append(os.Environ(), "PATH="+filepath.Dir(bin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup script: %v\n%s", err, out)
	}

	info, err := os.Stat(filepath.Join(root, "etc/remora/system_files/usr/local/bin/remora"))
	if err != nil {
		t.Fatalf("the overlay must carry remora: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("overlay remora is not executable: %v", info.Mode())
	}
}

// fakeVM makes every VM step pass, except that the script containing $FAIL_AT
// runs its error handling and then fails. The diagnostics run for real against
// the stubs.
const fakeVM = `vm_ssh() {
    local script
    if [ "$1" != bash ]; then script="$*"; else script=$(cat); fi
    case "$script" in
    *"bootc status: staged and booted"* | *"for d in staged booted"* | *"for boot in -1 0"*) bash -s -- "${@:4}" <<<"$script" ;;
    *"$FAIL_AT"*) { grep -E '^(set|trap) ' <<<"$script"; echo false; } | bash ;;
    esac
}
wait_for_ssh() { echo boot >"$WORK_DIR/last_boot_id"; [ "$1" = "initial VM boot" ] || echo boot2 >"$WORK_DIR/last_boot_id"; }
verify_staged() { :; }
verify_booted() { :; }
sleep() { :; }
QEMU_PID=
`

func TestEveryVMStepReportsItsFailure(t *testing.T) {
	for failAt, label := range map[string]string{
		"remora --help":  "remora binary check",
		"podman pull":    "base image pre-pull",
		"remora init":    "remora setup",
		"remora install": "remora install htop",
		"remora build":   "no-op rebuild check",
		"remora enable":  "timer lifecycle check",
	} {
		t.Run(label, func(t *testing.T) {
			_, stderr, err := runVerify(t, "sha256:staged", fakeVM+"run_vm_tests", "FAIL_AT="+failAt)
			checkDump(t, stderr, err, "false")
			if !strings.Contains(stderr, "[e2e ERROR] "+label+" failed") {
				t.Errorf("want %q reported as failed:\n%s", label, stderr)
			}
		})
	}
}

// A VM that never reboots still answers SSH, so its state can be reported.
func TestRebootTimeoutReportsVMState(t *testing.T) {
	bootID, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Skip("no boot_id")
	}
	_, stderr, err := runVerify(t, "sha256:staged",
		`QEMU_PID=$$; SSH_TIMEOUT_SEC=0; : >"$WORK_DIR/qemu.log"; trap - EXIT; wait_for_ssh reboot `+strings.TrimSpace(string(bootID)))
	if err == nil {
		t.Fatal("want a timeout")
	}
	for _, s := range []string{"=== QEMU serial log tail ===", "rpm -q ostree bootc", "\nstaged: ", "timed out waiting for reboot"} {
		if !strings.Contains(stderr, s) {
			t.Errorf("output lacks %q:\n%s", s, stderr)
		}
	}
}
