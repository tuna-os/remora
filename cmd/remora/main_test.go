package main

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/tuna-os/remora/internal/manifest"
	"github.com/tuna-os/remora/internal/shim"
)

// Contract tests for the CLI dispatcher run() in main.go.
//
// Only side-effect-free paths are exercised here: help/usage output, flag
// parsing errors, unknown-command rejection, a read-only `list` against an
// empty directory, and the argument-validation / missing-manifest branches of
// status/rebase/upgrade that return before any host call is made.
//
// CI's e2e smoke step (.github/workflows/ci.yml) only ever drives
// generate/install/list/apply — init, shims, the build-triggering branches of
// modify/build/upgrade/rebase, and enable/disable are covered by neither this
// file nor that smoke test. Those genuinely write to /etc, /usr/local/bin, or
// invoke systemctl/podman for real, which neither a unit test nor the current
// smoke harness should do without refactoring cmdInit/cmdShims to take an
// injectable root (see the coverage-gap issue this file's history points to).

func TestRunEmptyArgsPrintsUsage(t *testing.T) {
	for _, args := range [][]string{nil, {}} {
		if err := run(args); err != nil {
			t.Fatalf("run(%v) = %v, want nil (usage printed)", args, err)
		}
	}
}

func TestRunHelpVariantsSucceed(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"--help"}, {"help"}} {
		if err := run(args); err != nil {
			t.Fatalf("run(%v) = %v, want nil", args, err)
		}
	}
}

func TestUsageScopesRebootFlagsToApply(t *testing.T) {
	// `remora build` never receives --apply/--soft-reboot; the help text must
	// not claim it does (see issue #194).
	if strings.Contains(usage, "With apply/build:") {
		t.Fatal("usage claims reboot flags work with build; they are apply-only")
	}
	for _, want := range []string{
		"--apply              With apply: reboot immediately after switching",
		"--soft-reboot MODE   With apply: soft reboot, MODE is auto or required",
	} {
		if !strings.Contains(usage, want) {
			t.Errorf("usage missing %q", want)
		}
	}
}

func TestRunDirFlagRequiresValue(t *testing.T) {
	err := run([]string{"--dir"})
	if err == nil {
		t.Fatal("run([--dir]) = nil, want error")
	}
	if !strings.Contains(err.Error(), "--dir needs a value") {
		t.Fatalf("run([--dir]) error = %q, want it to mention the missing value", err)
	}
}

func TestRunUnknownCommandRejected(t *testing.T) {
	for _, args := range [][]string{{"bogus"}, {"--no-build", "bogus"}, {"--dir", "/tmp/x", "frobnicate"}} {
		err := run(args)
		if err == nil {
			t.Fatalf("run(%v) = nil, want unknown-command error", args)
		}
		if !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("run(%v) error = %q, want 'unknown command'", args, err)
		}
	}
}

func TestRunFlagsWithoutCommandPrintUsage(t *testing.T) {
	for _, args := range [][]string{{"--no-build"}, {"--remove"}, {"--dir", "/tmp/remora-test-does-not-exist"}} {
		if err := run(args); err != nil {
			t.Fatalf("run(%v) = %v, want nil (usage printed)", args, err)
		}
	}
}

func TestRunListInEmptyDirFailsSafely(t *testing.T) {
	err := run([]string{"--dir", t.TempDir(), "list"})
	if err == nil {
		t.Fatal("run([--dir <empty> list]) = nil, want error for missing manifest")
	}
}

func TestRunEnableDisabledNotInvokedOnHelp(t *testing.T) {
	// Sanity: --help must never reach the host-facing dispatch.
	if err := run([]string{"--help"}); err != nil {
		t.Fatalf("run([--help]) = %v, want nil", err)
	}
}

// cmdStatus never mutates anything — it only reads the manifest and shells
// out to bootc/systemctl for informational output — so it is safe to call
// directly in a unit test even without those binaries present. Neither the
// happy path nor the "not a bootc system" fallback was exercised anywhere
// (not by a unit test, and not by CI's e2e smoke, which only ever calls
// generate/install/list/apply): the misleading main_test.go package comment
// above claims host-touching subcommands are "exercised by the smoke test in
// CI", which is not true for status/init/shims/upgrade/rebase.
func TestCmdStatusNoManifest(t *testing.T) {
	if err := cmdStatus(t.TempDir()); err != nil {
		t.Fatalf("cmdStatus(<empty dir>) = %v, want nil (missing manifest is reported, not an error)", err)
	}
}

func TestCmdStatusWithManifest(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := cmdStatus(dir); err != nil {
		t.Fatalf("cmdStatus(<dir with manifest>) = %v, want nil", err)
	}
}

// cmdRebase must reject a wrong argument count before touching the manifest
// or the host at all.
func TestCmdRebaseRequiresExactlyOneArg(t *testing.T) {
	for _, args := range [][]string{nil, {}, {"a", "b"}} {
		err := cmdRebase(t.TempDir(), args, false)
		if err == nil {
			t.Fatalf("cmdRebase(%v) = nil, want error", args)
		}
		if !strings.Contains(err.Error(), "exactly one image ref") {
			t.Fatalf("cmdRebase(%v) error = %q, want it to mention the arg count", args, err)
		}
	}
}

// With no manifest present, cmdRebase and cmdUpgrade must fail on the load
// before reaching any host call (skopeo/podman/bootc), which is what keeps
// this path deterministic without those tools installed.
func TestCmdRebaseNoManifestFailsBeforeHostCall(t *testing.T) {
	err := cmdRebase(t.TempDir(), []string{"docker.io/library/debian"}, false)
	if err == nil {
		t.Fatal("cmdRebase(<empty dir>, ...) = nil, want error for missing manifest")
	}
}

func TestCmdUpgradeNoManifestFailsBeforeHostCall(t *testing.T) {
	err := cmdUpgrade(t.TempDir(), false)
	if err == nil {
		t.Fatal("cmdUpgrade(<empty dir>) = nil, want error for missing manifest")
	}
}

// putOnPath writes an executable stub to a temp dir and prepends it to PATH,
// so cmdStatus's bootc/systemctl calls can be driven explicitly instead of
// depending on whatever is (or isn't) actually installed on the test host.
func putOnPath(t *testing.T, name, script string) {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
}

// cmdStatus's fallback when bootc itself fails (not a bootc host, or no bootc
// binary at all) must not turn into an error — status is meant to degrade
// gracefully, not refuse to run off-target.
func TestCmdStatusToleratesMissingBootc(t *testing.T) {
	putOnPath(t, "bootc", "#!/bin/sh\nexit 1\n")
	putOnPath(t, "systemctl", "#!/bin/sh\nexit 0\n")

	dir := t.TempDir()
	m := &manifest.Manifest{}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}

	if err := cmdStatus(dir); err != nil {
		t.Fatalf("cmdStatus with a failing bootc = %v, want nil (degrades gracefully)", err)
	}
}

// exePath is what units call back into (`remora enable` installs a systemd
// unit that re-execs this path); a relative or empty result would install a
// unit that stops working the moment the working directory changes.
func TestExePathReturnsAbsolutePath(t *testing.T) {
	got := exePath()
	if got == "" {
		t.Fatal("exePath returned empty string")
	}
	if !filepath.IsAbs(got) {
		t.Errorf("exePath = %q, want an absolute path", got)
	}
}

// rebase --previous must fail clearly, before any host call, when no
// previous pin has been recorded.
func TestCmdRebasePreviousWithoutHistory(t *testing.T) {
	err := cmdRebase(t.TempDir(), []string{"--previous"}, false)
	if err == nil || !strings.Contains(err.Error(), "no previous base pin") {
		t.Fatalf("cmdRebase(--previous) error = %v, want missing-history error", err)
	}
}

func TestRunRollbackFlagValidation(t *testing.T) {
	dir := t.TempDir()
	if err := run([]string{"--dir", dir, "rollback", "extra"}); err == nil {
		t.Fatal("expected error for positional argument to rollback")
	}
	if err := run([]string{"--dir", dir, "rollback", "--clear", "--status"}); err == nil {
		t.Fatal("expected error when combining --clear and --status")
	}
}

func TestRunRollbackStatusAndClear(t *testing.T) {
	dir := t.TempDir()
	if err := run([]string{"--dir", dir, "rollback", "--status"}); err != nil {
		t.Fatalf("rollback --status on empty dir: %v", err)
	}
	if err := run([]string{"--dir", dir, "rollback", "--clear"}); err != nil {
		t.Fatalf("rollback --clear on empty dir: %v", err)
	}

	if err := manifest.SaveHold(dir, manifest.HoldRecord{
		DerivedDigest: "sha256:badderived",
		Base:          "quay.io/fedora/fedora-bootc@sha256:badbase",
	}); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--dir", dir, "rollback", "--status"}); err != nil {
		t.Fatalf("rollback --status with active hold: %v", err)
	}
	if err := run([]string{"--dir", dir, "rollback", "--clear"}); err != nil {
		t.Fatalf("rollback --clear with active hold: %v", err)
	}
	if hold, err := manifest.LoadHold(dir); err != nil || hold != nil {
		t.Fatalf("hold after --clear = (%+v, %v), want (nil, nil)", hold, err)
	}

	// Malformed hold fails --status and `status`, and can be cleared via --clear.
	if err := os.WriteFile(manifest.HoldPath(dir), []byte("{corrupt"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--dir", dir, "rollback", "--status"}); err == nil {
		t.Fatal("rollback --status succeeded on malformed hold")
	}
	if err := cmdStatus(dir); err == nil {
		t.Fatal("cmdStatus succeeded on malformed hold")
	}
	if err := run([]string{"--dir", dir, "rollback", "--clear"}); err != nil {
		t.Fatalf("rollback --clear on malformed hold: %v", err)
	}
}

func TestCmdApplyHoldAndClearOrdering(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Base: "quay.io/fedora/fedora-bootc", Packages: []string{"htop"}}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:badbase"); err != nil {
		t.Fatal(err)
	}
	if err := manifest.SaveHold(dir, manifest.HoldRecord{
		DerivedDigest: "sha256:badderived",
		Base:          "quay.io/fedora/fedora-bootc@sha256:badbase",
	}); err != nil {
		t.Fatal(err)
	}

	// When held, bootc switch must never be invoked.
	switchLog := filepath.Join(t.TempDir(), "switch.log")
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:badderived\n")
	putOnPath(t, "bootc", "#!/bin/sh\necho \"$*\" >> "+switchLog+"\n"+
		"if [ \"$1\" = \"status\" ]; then\n"+
		"  echo '{\"status\":{\"booted\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:good\"}}}}'\n"+
		"  exit 0\n"+
		"fi\n"+
		"exit 0\n")
	if err := cmdApply(dir, false, ""); err != nil {
		t.Fatalf("cmdApply while held: %v", err)
	}
	if logBytes, _ := os.ReadFile(switchLog); strings.Contains(string(logBytes), "switch") {
		t.Fatalf("bootc switch called while held: %q", string(logBytes))
	}

	// When a new image overtakes the hold, a failing bootc switch keeps the hold.
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc@sha256:newbase"); err != nil {
		t.Fatal(err)
	}
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:newderived\n")
	putOnPath(t, "bootc", "#!/bin/sh\n"+
		"if [ \"$1\" = \"status\" ]; then\n"+
		"  echo '{\"status\":{\"booted\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:good\"}}}}'\n"+
		"  exit 0\n"+
		"fi\n"+
		"exit 1\n")
	if err := cmdApply(dir, false, ""); err == nil {
		t.Fatal("cmdApply succeeded when bootc switch failed")
	}
	if hold, err := manifest.LoadHold(dir); err != nil || hold == nil {
		t.Fatalf("hold removed despite failed switch: (%+v, %v)", hold, err)
	}

	// Once bootc switch succeeds the hold stays: it still protects the base pin
	// until `remora upgrade` sees the registry serve a different base.
	putOnPath(t, "bootc", "#!/bin/sh\n"+
		"if [ \"$1\" = \"status\" ]; then\n"+
		"  echo '{\"status\":{\"booted\":{\"image\":{\"image\":{\"image\":\"localhost/remora:latest\"},\"imageDigest\":\"sha256:good\"}}}}'\n"+
		"  exit 0\n"+
		"fi\n"+
		"exit 0\n")
	if err := cmdApply(dir, false, ""); err != nil {
		t.Fatalf("cmdApply on new image: %v", err)
	}
	if hold, err := manifest.LoadHold(dir); err != nil || hold == nil {
		t.Fatalf("base-protecting hold dropped by a switch: (%+v, %v)", hold, err)
	}
}

// An option handed to `remora install` (the shims forward whatever followed
// `dnf install`) must not be recorded: the package list is written onto the
// package manager's command line in every later build. The whole argument
// list is refused, so the manifest is left exactly as it was.
func TestInstallRejectsOptionsAndLeavesManifestUnchanged(t *testing.T) {
	for _, opt := range []string{"-y", "--nogpgcheck", "--repofrompath=x,https://example.invalid/repo", "--"} {
		for _, pkgArgs := range [][]string{{"vim", opt}, {opt, "vim"}} {
			dir := t.TempDir()
			const before = "package_manager: dnf\npackages: [htop]\n"
			if err := os.WriteFile(manifest.Path(dir), []byte(before), 0o644); err != nil {
				t.Fatal(err)
			}
			args := append([]string{"--dir", dir, "--no-build", "install"}, pkgArgs...)
			err := run(args)
			if err == nil {
				t.Fatalf("install %v = nil, want error", pkgArgs)
			}
			if !strings.Contains(err.Error(), opt) {
				t.Errorf("install %v: error %q does not name the option", pkgArgs, err)
			}
			after, err := os.ReadFile(manifest.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != before {
				t.Errorf("install %v rewrote the manifest:\n%s", pkgArgs, after)
			}
		}
	}
}

// `remora remove` must still accept arguments starting with `-` so an operator
// can remove a flag that was already recorded in remora.yaml.
func TestRemoveAllowsExistingOptionEntries(t *testing.T) {
	dir := t.TempDir()
	const before = "package_manager: dnf\npackages: [--nogpgcheck, htop]\n"
	if err := os.WriteFile(manifest.Path(dir), []byte(before), 0o644); err != nil {
		t.Fatal(err)
	}
	const pinnedBase = "quay.io/fedora/fedora-bootc@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	if err := manifest.SaveBase(dir, pinnedBase); err != nil {
		t.Fatal(err)
	}
	if err := run([]string{"--dir", dir, "--no-build", "remove", "--nogpgcheck"}); err != nil {
		t.Fatalf("remove --nogpgcheck = %v, want nil", err)
	}
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Packages) != 1 || m.Packages[0] != "htop" {
		t.Fatalf("manifest packages after remove = %v, want [htop]", m.Packages)
	}
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = origStdout
	}()

	fn()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	origStderr := os.Stderr
	origLogger := slog.Default()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	defer func() {
		os.Stderr = origStderr
		slog.SetDefault(origLogger)
	}()

	fn()

	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestRunVerboseEmitsSlogDiagnosticsToStderr(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{
		Base:           "quay.io/fedora/fedora-bootc@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		PackageManager: "dnf",
		Packages:       []string{"htop"},
	}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}

	quietStderr := captureStderr(t, func() {
		if err := run([]string{"--dir", dir, "generate"}); err != nil {
			t.Fatalf("run(generate) = %v", err)
		}
	})
	if strings.Contains(quietStderr, "level=DEBUG") {
		t.Errorf("default run emitted debug logs to stderr:\n%s", quietStderr)
	}

	verboseStderr := captureStderr(t, func() {
		if err := run([]string{"--verbose", "--dir", dir, "generate"}); err != nil {
			t.Fatalf("run(--verbose generate) = %v", err)
		}
	})
	for _, want := range []string{"level=DEBUG", "phase=manifest.load", "phase=base.resolve", "phase=context.generate", "phase=reconcile"} {
		if !strings.Contains(verboseStderr, want) {
			t.Errorf("--verbose stderr missing %q:\n%s", want, verboseStderr)
		}
	}
}

func TestCmdModifyMissingManifestStillSuggestsInit(t *testing.T) {
	err := run([]string{"--dir", t.TempDir(), "install", "--no-build", "htop"})
	if err == nil || !strings.Contains(err.Error(), "remora init") {
		t.Fatalf("install without manifest error = %v, want remora init hint", err)
	}
}

func TestStartBuildErrorNamesPhase(t *testing.T) {
	putOnPath(t, "systemctl", "#!/bin/sh\nexit 1\n")
	err := startBuild()
	if err == nil || !strings.Contains(err.Error(), "starting build service") {
		t.Fatalf("startBuild error = %v, want failing phase name", err)
	}
}

func TestCmdApplySwitchErrorNamesPhase(t *testing.T) {
	putOnPath(t, "podman", "#!/bin/sh\necho sha256:built\n")
	putOnPath(t, "bootc", `#!/bin/sh
if [ "$1" = "status" ]; then
  echo '{"status":{"booted":{"image":{"imageDigest":"sha256:old"}}}}'
  exit 0
fi
exit 1
`)
	dir := t.TempDir()
	m := &manifest.Manifest{}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}
	err := cmdApply(dir, false, "")
	if err == nil || !strings.Contains(err.Error(), "bootc switch") {
		t.Fatalf("cmdApply error = %v, want bootc switch phase", err)
	}
}

func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(orig) })
	return &buf
}

func TestRunRemoraDiagnosticsEnvEnablesSlogDiagnostics(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{
		Base:           "quay.io/fedora/fedora-bootc@sha256:0000000000000000000000000000000000000000000000000000000000000000",
		PackageManager: "dnf",
		Packages:       []string{"htop"},
	}
	if err := m.Save(dir); err != nil {
		t.Fatal(err)
	}

	t.Setenv("REMORA_DIAGNOSTICS", "0")
	offStderr := captureStderr(t, func() {
		if err := run([]string{"--dir", dir, "generate"}); err != nil {
			t.Fatalf("run(generate) = %v", err)
		}
	})
	if strings.Contains(offStderr, "level=DEBUG") {
		t.Errorf("REMORA_DIAGNOSTICS=0 emitted debug logs:\n%s", offStderr)
	}

	t.Setenv("REMORA_DIAGNOSTICS", "1")
	onStderr := captureStderr(t, func() {
		if err := run([]string{"--dir", dir, "generate"}); err != nil {
			t.Fatalf("run(generate) with REMORA_DIAGNOSTICS=1 = %v", err)
		}
	})
	for _, want := range []string{"level=DEBUG", "phase=manifest.load", "phase=base.resolve", "phase=context.generate", "phase=reconcile"} {
		if !strings.Contains(onStderr, want) {
			t.Errorf("REMORA_DIAGNOSTICS=1 stderr missing %q:\n%s", want, onStderr)
		}
	}
}

func TestStartBuildEmitsStartCompletionAndErrorEvents(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		putOnPath(t, "systemctl", "#!/bin/sh\nexit 0\n")
		buf := captureSlog(t)
		if err := startBuild(); err != nil {
			t.Fatalf("startBuild() = %v", err)
		}
		out := buf.String()
		for _, want := range []string{"phase=build.start", "starting build service", "started build service", "duration_ms="} {
			if !strings.Contains(out, want) {
				t.Errorf("slog output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("failure", func(t *testing.T) {
		putOnPath(t, "systemctl", "#!/bin/sh\nexit 1\n")
		buf := captureSlog(t)
		if err := startBuild(); err == nil {
			t.Fatal("startBuild() = nil, want error")
		}
		out := buf.String()
		for _, want := range []string{"phase=build.start", "error_category=systemd_error", "duration_ms="} {
			if !strings.Contains(out, want) {
				t.Errorf("slog output missing %q:\n%s", want, out)
			}
		}
	})
}

func TestCmdShimsErrorEmitsSlogCategory(t *testing.T) {
	dir := t.TempDir()
	buf := captureSlog(t)
	if err := os.WriteFile(filepath.Join(dir, "remora.yaml"), []byte("packages: [unclosed"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := cmdShims(dir, false)
	if err == nil {
		t.Fatal("cmdShims with malformed manifest = nil, want error")
	}
	out := buf.String()
	if !strings.Contains(out, "error_category=manifest_parse_error") {
		t.Errorf("slog output missing error_category=manifest_parse_error:\n%s", out)
	}

	t.Run("install failure and success", func(t *testing.T) {
		m := &manifest.Manifest{PackageManager: "dnf"}
		stateDir := t.TempDir()
		if err := m.Save(stateDir); err != nil {
			t.Fatal(err)
		}
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		if err := cmdShimsIn(stateDir, blocker, false); err == nil {
			t.Fatal("cmdShimsIn on file path = nil, want error")
		}
		if !strings.Contains(buf.String(), "phase=shims.install") || !strings.Contains(buf.String(), "error_category=shim_error") {
			t.Errorf("install failure slog = %q", buf.String())
		}

		shimDir := t.TempDir()
		buf.Reset()
		if err := cmdShimsIn(stateDir, shimDir, false); err != nil {
			t.Fatalf("cmdShimsIn install = %v", err)
		}
		if !strings.Contains(buf.String(), "phase=shims.install") || !strings.Contains(buf.String(), "duration_ms=") {
			t.Errorf("install success slog = %q", buf.String())
		}
		buf.Reset()
		if err := cmdShimsIn(stateDir, shimDir, true); err != nil {
			t.Fatalf("cmdShimsIn remove = %v", err)
		}
		if !strings.Contains(buf.String(), "phase=shims.remove") || !strings.Contains(buf.String(), "duration_ms=") {
			t.Errorf("remove success slog = %q", buf.String())
		}
	})
}

func TestRunNixFlagOnlyWithInstallRemove(t *testing.T) {
	err := run([]string{"--dir", t.TempDir(), "--nix", "list"})
	if err == nil || !strings.Contains(err.Error(), "--nix") {
		t.Fatalf("err = %v", err)
	}
}

func TestRunNixFlagRejectedForOtherCommands(t *testing.T) {
	err := run([]string{"--dir", t.TempDir(), "list", "--nix"})
	if err == nil || !strings.Contains(err.Error(), "--nix only applies to install and remove") {
		t.Fatalf("err = %v", err)
	}
}

func writeNixTestManifest(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(manifest.Path(dir), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const nixTestHead = "base: quay.io/fedora/fedora-bootc:42\npackage_manager: dnf\npackages: [htop]\n"
const nixTestSection = "nix:\n  nixpkgs: github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567\n  packages: [ripgrep]\n"

func TestRunInstallRemoveNixNoBuild(t *testing.T) {
	dir := writeNixTestManifest(t, nixTestHead+nixTestSection)
	if err := run([]string{"--dir", dir, "--no-build", "install", "--nix", "helix"}); err != nil {
		t.Fatal(err)
	}
	m, err := manifest.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if m.Nix == nil || strings.Join(m.Nix.Packages, " ") != "ripgrep helix" || strings.Join(m.Packages, " ") != "htop" {
		t.Fatalf("after install: %+v", m)
	}
	if err := run([]string{"--dir", dir, "--no-build", "remove", "--nix", "ripgrep", "helix"}); err != nil {
		t.Fatal(err)
	}
	if m, err = manifest.Load(dir); err != nil {
		t.Fatal(err)
	}
	if m.Nix != nil {
		t.Fatalf("nix section should be gone: %+v", m.Nix)
	}
}

func TestRunNixWithoutSection(t *testing.T) {
	dir := writeNixTestManifest(t, nixTestHead)
	err := run([]string{"--dir", dir, "--no-build", "install", "--nix", "helix"})
	if err == nil || !strings.Contains(err.Error(), "no nix: section") {
		t.Fatalf("install err = %v", err)
	}
	if err := run([]string{"--dir", dir, "--no-build", "remove", "--nix", "helix"}); err != nil {
		t.Fatalf("remove --nix without a section should be a no-op, got %v", err)
	}
}

func TestRunHelpBeforeSubcommandPrintsUsage(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		args []string
	}{
		{"help", []string{"help"}},
		{"--help", []string{"--help"}},
		{"-h", []string{"-h"}},
		{"--dir then -h", []string{"--dir", dir, "-h"}},
		{"--dir then --help", []string{"--dir", dir, "--help"}},
		{"--dir then help", []string{"--dir", dir, "help"}},
		{"-h before install", []string{"-h", "install"}},
		{"--help before install", []string{"--help", "install"}},
		{"help before install", []string{"help", "install"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			out := captureStdout(t, func() { err = run(tc.args) })
			if err != nil {
				t.Fatalf("run(%v) = %v, want nil", tc.args, err)
			}
			if !strings.Contains(out, "Usage: remora") {
				t.Fatalf("run(%v) stdout = %q, want usage text", tc.args, out)
			}
		})
	}
}

func TestRunHelpAfterSubcommandNotTreatedAsHelp(t *testing.T) {
	const pinnedBase = "quay.io/fedora/fedora-bootc@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	setupDir := func(t *testing.T, pkgs []string) string {
		t.Helper()
		dir := t.TempDir()
		var b strings.Builder
		b.WriteString("base: quay.io/fedora/fedora-bootc\npackage_manager: dnf\npackages:\n")
		for _, p := range pkgs {
			b.WriteString("  - " + p + "\n")
		}
		if err := os.WriteFile(manifest.Path(dir), []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := manifest.SaveBase(dir, pinnedBase); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	cases := []struct {
		name         string
		initialPkgs  []string
		cmd          []string
		wantErr      bool
		wantInPkg    string
		wantNotInPkg string
	}{
		{"install help", []string{"htop"}, []string{"install", "--no-build", "help"}, false, "help", ""},
		{"install -h", []string{"htop"}, []string{"install", "--no-build", "-h"}, true, "", ""},
		{"install --help", []string{"htop"}, []string{"install", "--no-build", "--help"}, true, "", ""},
		{"remove help", []string{"help", "htop"}, []string{"remove", "--no-build", "help"}, false, "", "help"},
		{"remove -h", []string{"-h", "htop"}, []string{"remove", "--no-build", "-h"}, false, "", "-h"},
		{"remove --help", []string{"--help", "htop"}, []string{"remove", "--no-build", "--help"}, false, "", "--help"},
		{"rebase help", []string{"htop"}, []string{"rebase", "--no-build", "help"}, true, "", ""},
		{"rebase -h", []string{"htop"}, []string{"rebase", "--no-build", "-h"}, true, "", ""},
		{"rebase --help", []string{"htop"}, []string{"rebase", "--no-build", "--help"}, true, "", ""},
	}

	putOnPath(t, "skopeo", "#!/bin/sh\nexit 1\n")
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := setupDir(t, tc.initialPkgs)
			args := append([]string{"--dir", dir}, tc.cmd...)
			var err error
			out := captureStdout(t, func() { err = run(args) })
			if strings.Contains(out, "Usage: remora") {
				t.Fatalf("run(%v) printed usage:\n%s", args, out)
			}
			if tc.wantErr {
				if err == nil {
					t.Fatalf("run(%v) = nil, want error", args)
				}
				return
			}
			if err != nil {
				t.Fatalf("run(%v) = %v, want nil", args, err)
			}
			m, loadErr := manifest.Load(dir)
			if loadErr != nil {
				t.Fatal(loadErr)
			}
			if tc.wantInPkg != "" && !slices.Contains(m.Packages, tc.wantInPkg) {
				t.Fatalf("manifest packages = %v, want %q added", m.Packages, tc.wantInPkg)
			}
			if tc.wantNotInPkg != "" && slices.Contains(m.Packages, tc.wantNotInPkg) {
				t.Fatalf("manifest packages = %v, want %q removed", m.Packages, tc.wantNotInPkg)
			}
		})
	}
}

func TestRunCommandSpecificFlagsRejectedOutsideCommand(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name     string
		args     []string
		wantFlag string
	}{
		{"install --status", []string{"--dir", dir, "install", "--status", "foo"}, "--status"},
		{"--status install", []string{"--dir", dir, "--status", "install", "foo"}, "--status"},
		{"install --clear", []string{"--dir", dir, "install", "--clear"}, "--clear"},
		{"install --remove", []string{"--dir", dir, "install", "--remove"}, "--remove"},
		{"remove --apply", []string{"--dir", dir, "remove", "--apply"}, "--apply"},
		{"install --soft-reboot", []string{"--dir", dir, "install", "--soft-reboot", "auto"}, "--soft-reboot"},
		{"build --no-build", []string{"--dir", dir, "build", "--no-build"}, "--no-build"},
		{"--no-build build", []string{"--dir", dir, "--no-build", "build"}, "--no-build"},
		{"apply --no-build", []string{"--dir", dir, "apply", "--no-build"}, "--no-build"},
		{"list --no-build", []string{"--dir", dir, "list", "--no-build"}, "--no-build"},
		{"status --no-build", []string{"--dir", dir, "status", "--no-build"}, "--no-build"},
		{"generate --no-build", []string{"--dir", dir, "generate", "--no-build"}, "--no-build"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := run(tc.args)
			if err == nil {
				t.Fatalf("run(%v) = nil, want error naming %s", tc.args, tc.wantFlag)
			}
			if !strings.Contains(err.Error(), tc.wantFlag) {
				t.Fatalf("run(%v) error = %q, want it to name %s", tc.args, err, tc.wantFlag)
			}
		})
	}
}

func TestRunNoArgCommandsRejectExtraArgs(t *testing.T) {
	const pinnedBase = "quay.io/fedora/fedora-bootc@sha256:0000000000000000000000000000000000000000000000000000000000000000"

	type setupKind int
	const (
		setupEmpty setupKind = iota
		setupPinnedManifest
		setupUnpinnedManifest
		setupBogusPMManifest
	)

	cases := []struct {
		name      string
		setup     setupKind
		cmd       []string
		wantInErr string
	}{
		{"init help", setupEmpty, []string{"init", "help"}, "init takes no arguments"},
		{"init -h", setupEmpty, []string{"init", "-h"}, "init takes no arguments"},
		{"init --help", setupEmpty, []string{"init", "--help"}, "init takes no arguments"},
		{"init extra", setupEmpty, []string{"init", "foo"}, "init takes no arguments"},
		{"list help", setupPinnedManifest, []string{"list", "help"}, "list takes no arguments"},
		{"list -h", setupPinnedManifest, []string{"list", "-h"}, "list takes no arguments"},
		{"list --help", setupPinnedManifest, []string{"list", "--help"}, "list takes no arguments"},
		{"list extra", setupPinnedManifest, []string{"list", "foo"}, "list takes no arguments"},
		{"build help", setupPinnedManifest, []string{"build", "help"}, "build takes no arguments"},
		{"build -h", setupPinnedManifest, []string{"build", "-h"}, "build takes no arguments"},
		{"build --help", setupPinnedManifest, []string{"build", "--help"}, "build takes no arguments"},
		{"build extra", setupPinnedManifest, []string{"build", "foo"}, "build takes no arguments"},
		{"apply help", setupPinnedManifest, []string{"apply", "help"}, "apply takes no arguments"},
		{"apply -h", setupPinnedManifest, []string{"apply", "-h"}, "apply takes no arguments"},
		{"apply --help", setupPinnedManifest, []string{"apply", "--help"}, "apply takes no arguments"},
		{"apply --apply -h", setupPinnedManifest, []string{"apply", "--apply", "-h"}, "apply takes no arguments"},
		{"apply extra", setupPinnedManifest, []string{"apply", "foo"}, "apply takes no arguments"},
		{"upgrade help", setupUnpinnedManifest, []string{"upgrade", "help"}, "upgrade takes no arguments"},
		{"upgrade -h", setupUnpinnedManifest, []string{"upgrade", "-h"}, "upgrade takes no arguments"},
		{"upgrade --help", setupUnpinnedManifest, []string{"upgrade", "--help"}, "upgrade takes no arguments"},
		{"upgrade extra", setupUnpinnedManifest, []string{"upgrade", "foo"}, "upgrade takes no arguments"},
		{"generate help", setupPinnedManifest, []string{"generate", "help"}, "generate takes no arguments"},
		{"generate -h", setupPinnedManifest, []string{"generate", "-h"}, "generate takes no arguments"},
		{"generate --help", setupPinnedManifest, []string{"generate", "--help"}, "generate takes no arguments"},
		{"generate extra", setupPinnedManifest, []string{"generate", "foo"}, "generate takes no arguments"},
		{"enable help", setupEmpty, []string{"enable", "help"}, "enable takes no arguments"},
		{"enable -h", setupEmpty, []string{"enable", "-h"}, "enable takes no arguments"},
		{"enable --help", setupEmpty, []string{"enable", "--help"}, "enable takes no arguments"},
		{"enable extra", setupEmpty, []string{"enable", "foo"}, "enable takes no arguments"},
		{"disable help", setupEmpty, []string{"disable", "help"}, "disable takes no arguments"},
		{"disable -h", setupEmpty, []string{"disable", "-h"}, "disable takes no arguments"},
		{"disable --help", setupEmpty, []string{"disable", "--help"}, "disable takes no arguments"},
		{"disable extra", setupEmpty, []string{"disable", "foo"}, "disable takes no arguments"},
		{"status help", setupPinnedManifest, []string{"status", "help"}, "status takes no arguments"},
		{"status -h", setupPinnedManifest, []string{"status", "-h"}, "status takes no arguments"},
		{"status --help", setupPinnedManifest, []string{"status", "--help"}, "status takes no arguments"},
		{"status extra", setupPinnedManifest, []string{"status", "foo"}, "status takes no arguments"},
		{"shims help", setupBogusPMManifest, []string{"shims", "help"}, "shims takes no arguments"},
		{"shims -h", setupBogusPMManifest, []string{"shims", "-h"}, "shims takes no arguments"},
		{"shims --help", setupBogusPMManifest, []string{"shims", "--help"}, "shims takes no arguments"},
		{"shims --remove --help", setupBogusPMManifest, []string{"shims", "--remove", "--help"}, "shims takes no arguments"},
		{"shims extra", setupBogusPMManifest, []string{"shims", "foo"}, "shims takes no arguments"},
		{"rollback help", setupPinnedManifest, []string{"rollback", "help"}, "rollback takes no positional arguments"},
		{"rollback -h", setupPinnedManifest, []string{"rollback", "-h"}, "rollback takes no positional arguments"},
		{"rollback --help", setupPinnedManifest, []string{"rollback", "--help"}, "rollback takes no positional arguments"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			switch tc.setup {
			case setupPinnedManifest:
				if err := os.WriteFile(manifest.Path(dir), []byte("base: quay.io/fedora/fedora-bootc\npackage_manager: dnf\npackages: [htop]\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := manifest.SaveBase(dir, pinnedBase); err != nil {
					t.Fatal(err)
				}
			case setupUnpinnedManifest:
				if err := os.WriteFile(manifest.Path(dir), []byte("base: quay.io/fedora/fedora-bootc:latest\npackage_manager: dnf\npackages: [htop]\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			case setupBogusPMManifest:
				if err := os.WriteFile(manifest.Path(dir), []byte("package_manager: bogus\npackages: []\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			callsLog := filepath.Join(t.TempDir(), "calls.log")
			for _, tool := range []string{"systemctl", "podman", "bootc", "skopeo"} {
				putOnPath(t, tool, "#!/bin/sh\necho \""+tool+" $*\" >> "+callsLog+"\nexit 1\n")
			}

			args := append([]string{"--dir", dir}, tc.cmd...)
			var err error
			out := captureStdout(t, func() { err = run(args) })
			if err == nil || !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("run(%v) = %v, want error containing %q", args, err, tc.wantInErr)
			}
			if out != "" {
				t.Fatalf("run(%v) wrote unexpected stdout:\n%s", args, out)
			}
			if tc.setup == setupEmpty {
				if _, statErr := os.Stat(manifest.Path(dir)); !os.IsNotExist(statErr) {
					t.Fatalf("run(%v) created manifest unexpectedly", args)
				}
			}
			if _, statErr := os.Stat(filepath.Join(dir, "Containerfile")); !os.IsNotExist(statErr) {
				t.Fatalf("run(%v) generated Containerfile unexpectedly", args)
			}
			if calls, _ := os.ReadFile(callsLog); len(calls) > 0 {
				t.Fatalf("run(%v) invoked host tools:\n%s", args, calls)
			}
		})
	}
}

func TestListAndStatusIncludeNixPackages(t *testing.T) {
	const nixOnly = "packages: []\nnix:\n  nixpkgs: github:NixOS/nixpkgs/0123456789abcdef0123456789abcdef01234567\n  packages: [ripgrep, helix]\n"
	output := func(t *testing.T, cmd, body string) string {
		t.Helper()
		dir := writeNixTestManifest(t, body)
		return captureStdout(t, func() {
			if err := run([]string{"--dir", dir, cmd}); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, tc := range []struct{ name, body, want string }{
		{"nix only", nixOnly, "ripgrep (nix)\nhelix (nix)\n"},
		{"both kinds", nixTestHead + nixTestSection, "htop\nripgrep (nix)\n"},
		{"no nix section", "packages: [htop, vim]\n", "htop\nvim\n"},
	} {
		t.Run("list "+tc.name, func(t *testing.T) {
			if got := output(t, "list", tc.body); got != tc.want {
				t.Errorf("list = %q, want %q", got, tc.want)
			}
		})
	}
	for _, tc := range []struct{ name, body, want string }{
		{"nix only", nixOnly, "packages:      0 layered, 2 nix\n"},
		{"no nix section", nixTestHead, "packages:      1 layered\n"},
	} {
		t.Run("status "+tc.name, func(t *testing.T) {
			if got := output(t, "status", tc.body); !strings.Contains(got, tc.want) {
				t.Errorf("status = %q, want line %q", got, tc.want)
			}
		})
	}
}

func TestRunDirIsNormalised(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	// os.Getwd may spell the temp dir differently than TempDir does.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"state":        filepath.Join(cwd, "state"),
		"/etc/remora/": manifest.DefaultDir,
	} {
		got, err := resolveDir(in)
		if err != nil || got != want {
			t.Errorf("resolveDir(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestRunDirRejectsEmptyValue(t *testing.T) {
	// An empty value must not silently select the current directory.
	t.Chdir(t.TempDir())
	err := run([]string{"--dir", "", "list"})
	if err == nil || !strings.Contains(err.Error(), "--dir must not be empty") {
		t.Fatalf("run(--dir \"\" list) = %v, want empty-value error", err)
	}
}

func TestRunRelativeDirPassedOnAsAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir("state", 0o755); err != nil {
		t.Fatal(err)
	}
	m := &manifest.Manifest{PackageManager: "dnf", Packages: []string{}}
	if err := m.Save("state"); err != nil {
		t.Fatal(err)
	}
	base := "quay.io/fedora/fedora-bootc@sha256:" + strings.Repeat("a", 64)
	if err := manifest.SaveBase("state", base); err != nil {
		t.Fatal(err)
	}
	var runErr error
	out := captureStdout(t, func() { runErr = run([]string{"--dir", "state", "generate"}) })
	if runErr != nil {
		t.Fatalf("run(--dir state generate) = %v", runErr)
	}
	want := "generated " + filepath.Join(cwd, "state", "Containerfile")
	if !strings.Contains(out, want) {
		t.Fatalf("output = %q, want it to contain %q", out, want)
	}
}

// On fedora-bootc /usr/local is part of the read-only image.
func TestShimsFallBackToOverlayOnReadOnlyDir(t *testing.T) {
	stateDir, shimDir := t.TempDir(), t.TempDir()
	overlay := overlayShimDir(stateDir, shimDir)
	readOnly := &os.PathError{Op: "open", Path: shimDir, Err: syscall.EROFS}

	err := installShims(stateDir, shimDir, func(d string) ([]string, error) {
		if d == shimDir {
			return nil, readOnly
		}
		path, err := shim.InstallBootc(d)
		return []string{path}, err
	})
	if err != nil {
		t.Fatalf("installShims = %v", err)
	}
	if _, err := os.Stat(filepath.Join(overlay, shim.BootcName)); err != nil {
		t.Fatalf("wrapper not in the overlay: %v", err)
	}

	count, err := removeShims(stateDir, shimDir, func(d string) ([]string, error) {
		if d == shimDir {
			return nil, readOnly
		}
		return shim.Remove(d)
	})
	if err != nil || count != 1 {
		t.Fatalf("removeShims = %d, %v, want 1, nil", count, err)
	}
	if _, err := os.Stat(filepath.Join(overlay, shim.BootcName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("wrapper still in the overlay: %v", err)
	}
}

func TestResetRef(t *testing.T) {
	dir := t.TempDir()
	if got := resetRef(dir, &manifest.Manifest{}); got != "" {
		t.Errorf("no pin: got %q", got)
	}
	if err := manifest.SaveBase(dir, "quay.io/fedora/fedora-bootc:latest@sha256:abc"); err != nil {
		t.Fatal(err)
	}
	if got := resetRef(dir, &manifest.Manifest{}); got != "quay.io/fedora/fedora-bootc:latest" {
		t.Errorf("followed base: got %q", got)
	}
	if got := resetRef(dir, &manifest.Manifest{Base: "ghcr.io/x/y:z"}); got != "ghcr.io/x/y:z" {
		t.Errorf("explicit base: got %q", got)
	}
}
