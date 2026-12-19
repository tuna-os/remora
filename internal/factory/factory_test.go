package factory

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/remora/internal/manifest"
)

func TestQuadletContent(t *testing.T) {
	m := &manifest.Manifest{}
	q := Quadlet(m, "/etc/remora", "/usr/bin/remora")
	for _, w := range []string{
		"ImageTag=localhost/remora:latest",
		"Pull=newer",
		"SetWorkingDirectory=/etc/remora",
		"PodmanArgs=--timestamp 0",
		"ExecStartPre=-/usr/bin/remora --dir /etc/remora upgrade --no-build",
		"ExecStartPost=/usr/bin/remora --dir /etc/remora apply",
		"podman image prune",
	} {
		if !strings.Contains(q, w) {
			t.Errorf("quadlet missing %q", w)
		}
	}
}

func TestQuadletCustomImage(t *testing.T) {
	m := &manifest.Manifest{Image: "localhost/myhost:latest"}
	q := Quadlet(m, "/etc/remora", "/usr/bin/remora")
	if !strings.Contains(q, "ImageTag=localhost/myhost:latest") {
		t.Fatal("custom image tag not respected")
	}
}

func TestTimerSchedule(t *testing.T) {
	m := &manifest.Manifest{Schedule: "weekly"}
	tm := Timer(m)
	if !strings.Contains(tm, "OnCalendar=weekly") {
		t.Fatal("custom schedule not respected")
	}
	if !strings.Contains(tm, "Persistent=true") {
		t.Fatal("timer must be persistent")
	}
}

func TestUupdDropin(t *testing.T) {
	d := UupdDropin()
	if !strings.Contains(d, "Wants="+ServiceName) || !strings.Contains(d, "After="+ServiceName) {
		t.Fatal("uupd drop-in must order the rebuild before uupd:", d)
	}
}

func TestWriteContext(t *testing.T) {
	dir := t.TempDir()
	m := &manifest.Manifest{Packages: []string{"htop"}}
	if err := WriteContext(dir, m, "base:latest", "dnf", ""); err != nil {
		t.Fatal(err)
	}
	cf, err := os.ReadFile(filepath.Join(dir, "Containerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cf), "FROM base:latest") {
		t.Fatal("Containerfile missing base")
	}
	for _, sub := range []string{"build_files", "system_files"} {
		if fi, err := os.Stat(filepath.Join(dir, sub)); err != nil || !fi.IsDir() {
			t.Fatalf("missing %s dir", sub)
		}
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestInstallUupdHook(t *testing.T) {
	root := t.TempDir()
	if err := InstallUupdHook(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, UupdDropinPath)
	if got := readFile(t, path); got != UupdDropin() {
		t.Errorf("drop-in content mismatch:\n got %q\nwant %q", got, UupdDropin())
	}
	// Parent dirs must be created (uupd.service.d is a new tree under root).
	if fi, err := os.Stat(filepath.Dir(path)); err != nil || !fi.IsDir() {
		t.Fatalf("drop-in parent dir not created: %v", err)
	}
	// Nothing may be written outside root.
	if _, err := os.Stat(filepath.Join("/etc/systemd/system/uupd.service.d", "10-remora.conf")); !os.IsNotExist(err) {
		t.Errorf("install wrote outside root (host /etc touched): %v", err)
	}
}

func TestInstallUnits(t *testing.T) {
	root := t.TempDir()
	dir := "/srv/remora"
	exe := "/usr/bin/remora"
	m := &manifest.Manifest{}
	// /etc/systemd/system exists on real systemd hosts but not under a temp
	// root; InstallUnits only creates the quadlet dir (its own tree).
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(TimerPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	var reloaded int
	err := InstallUnits(m, dir, root, exe, func() error {
		reloaded++
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if reloaded != 1 {
		t.Errorf("reload called %d times, want 1", reloaded)
	}
	quadletPath := filepath.Join(root, QuadletPath)
	timerPath := filepath.Join(root, TimerPath)
	if got := readFile(t, quadletPath); got != Quadlet(m, dir, exe) {
		t.Errorf("quadlet content mismatch:\n got %q\nwant %q", got, Quadlet(m, dir, exe))
	}
	if got := readFile(t, timerPath); got != Timer(m) {
		t.Errorf("timer content mismatch:\n got %q\nwant %q", got, Timer(m))
	}
	for _, p := range []string{quadletPath, timerPath} {
		if fi, err := os.Stat(filepath.Dir(p)); err != nil || !fi.IsDir() {
			t.Fatalf("parent dir %s not created: %v", filepath.Dir(p), err)
		}
	}
}

func TestInstallUnitsReloadErrorPropagates(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, filepath.Dir(TimerPath)), 0o755); err != nil {
		t.Fatal(err)
	}
	want := errors.New("daemon-reload failed")
	err := InstallUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", func() error {
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("reload error not propagated: got %v, want %v", err, want)
	}
	// Files must still have been written before the reload attempt.
	if _, err := os.Stat(filepath.Join(root, QuadletPath)); err != nil {
		t.Errorf("quadlet missing when reload fails: %v", err)
	}
}

func TestInstallUnitsFailureStopsBeforeReload(t *testing.T) {
	// Make the quadlet dir uncreatable so the first MkdirAll fails.
	root := t.TempDir()
	blocker := filepath.Join(root, "etc")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	reloaded := false
	err := InstallUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", func() error {
		reloaded = true
		return nil
	})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if reloaded {
		t.Error("reload must not run when a write step fails")
	}
}

// The quadlet's ExecStartPre refreshes the base pin immediately before the
// build. If that command did not also rewrite the Containerfile, the build
// would keep using the previous FROM digest and the base would never actually
// update on the timer path. Assert the unit still calls a command that does
// both, and that it runs before the build rather than after.
func TestQuadletRefreshesContextBeforeBuilding(t *testing.T) {
	q := Quadlet(&manifest.Manifest{}, "/etc/remora", "/usr/bin/remora")
	pre := strings.Index(q, "ExecStartPre=-/usr/bin/remora --dir /etc/remora upgrade --no-build")
	if pre < 0 {
		t.Fatal("quadlet must refresh the base pin (and context) before building")
	}
	post := strings.Index(q, "ExecStartPost=/usr/bin/remora --dir /etc/remora apply")
	if post < 0 {
		t.Fatal("quadlet must rebase after building")
	}
	if pre > post {
		t.Error("the pin refresh must precede the rebase")
	}
	// Tolerating a failed refresh is deliberate: an unreachable registry
	// must not block a rebuild of the pin we already have.
	if !strings.Contains(q, "ExecStartPre=-") {
		t.Error("the pin refresh must be prefixed with - so a registry outage does not fail the build")
	}
}

// RemoveUupdHook undoes InstallUupdHook and is a no-op when the hook is
// already gone, so `remora disable` is safe to repeat and safe without uupd.
func TestRemoveUupdHook(t *testing.T) {
	root := t.TempDir()
	if err := InstallUupdHook(root); err != nil {
		t.Fatal(err)
	}
	if err := RemoveUupdHook(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, UupdDropinPath)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("drop-in still present after removal: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Errorf("empty drop-in dir left behind: %v", err)
	}
	if err := RemoveUupdHook(root); err != nil {
		t.Errorf("second removal = %v, want nil", err)
	}
}

// Another package's drop-in in the same directory must survive.
func TestRemoveUupdHookKeepsOtherDropins(t *testing.T) {
	root := t.TempDir()
	if err := InstallUupdHook(root); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, filepath.Dir(UupdDropinPath), "20-other.conf")
	if err := os.WriteFile(other, []byte("[Service]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := RemoveUupdHook(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("unrelated drop-in removed: %v", err)
	}
}

// recordSystemctl returns a systemctl stand-in that records each call and
// fails the call whose first argument is failOn.
func recordSystemctl(calls *[]string, failOn string) func(...string) error {
	return func(args ...string) error {
		*calls = append(*calls, strings.Join(args, " "))
		if len(args) > 0 && args[0] == failOn {
			return errors.New(failOn + " failed")
		}
		return nil
	}
}

func assertCalls(t *testing.T, got []string, want ...string) {
	t.Helper()
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("systemctl calls = %q, want %q", got, want)
	}
}

func TestEnableTriggersWithUupd(t *testing.T) {
	root := t.TempDir()
	var calls []string
	if err := EnableTriggers(root, true, recordSystemctl(&calls, "")); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, calls, "enable --now "+TimerName, "daemon-reload")
	if got := readFile(t, filepath.Join(root, UupdDropinPath)); got != UupdDropin() {
		t.Errorf("uupd hook not armed: got %q", got)
	}
}

func TestEnableTriggersWithoutUupdLeavesHookAlone(t *testing.T) {
	root := t.TempDir()
	var calls []string
	if err := EnableTriggers(root, false, recordSystemctl(&calls, "")); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, calls, "enable --now "+TimerName)
	if _, err := os.Stat(filepath.Join(root, UupdDropinPath)); !os.IsNotExist(err) {
		t.Errorf("hook written on a host without uupd: %v", err)
	}
}

func TestEnableTriggersTimerFailureStopsBeforeHook(t *testing.T) {
	root := t.TempDir()
	var calls []string
	if err := EnableTriggers(root, true, recordSystemctl(&calls, "enable")); err == nil {
		t.Fatal("EnableTriggers = nil, want the timer error")
	}
	assertCalls(t, calls, "enable --now "+TimerName)
	if _, err := os.Stat(filepath.Join(root, UupdDropinPath)); !os.IsNotExist(err) {
		t.Errorf("hook written after the timer failed to enable: %v", err)
	}
}

// disable is how a user stops remora rebasing the host; the uupd hook drives
// rebuilds on its own, so it must go too, even when uupd is not detected.
func TestDisableTriggersRemovesHook(t *testing.T) {
	root := t.TempDir()
	if err := InstallUupdHook(root); err != nil {
		t.Fatal(err)
	}
	var calls []string
	if err := DisableTriggers(root, recordSystemctl(&calls, "")); err != nil {
		t.Fatal(err)
	}
	assertCalls(t, calls, "disable --now "+TimerName, "daemon-reload")
	if _, err := os.Stat(filepath.Join(root, UupdDropinPath)); !os.IsNotExist(err) {
		t.Errorf("uupd hook survived disable: %v", err)
	}
}

func TestDisableTriggersTimerFailureKeepsHook(t *testing.T) {
	root := t.TempDir()
	if err := InstallUupdHook(root); err != nil {
		t.Fatal(err)
	}
	var calls []string
	if err := DisableTriggers(root, recordSystemctl(&calls, "disable")); err == nil {
		t.Fatal("DisableTriggers = nil, want the timer error")
	}
	assertCalls(t, calls, "disable --now "+TimerName)
	if _, err := os.Stat(filepath.Join(root, UupdDropinPath)); err != nil {
		t.Errorf("hook touched after the timer failed to disable: %v", err)
	}
}

func TestArmUupdHookReloadErrorPropagates(t *testing.T) {
	root := t.TempDir()
	var calls []string
	err := ArmUupdHook(root, recordSystemctl(&calls, "daemon-reload"))
	if err == nil || !strings.Contains(err.Error(), "reloading systemd") {
		t.Fatalf("ArmUupdHook = %v, want reloading systemd error", err)
	}
	if _, err := os.Stat(filepath.Join(root, UupdDropinPath)); err != nil {
		t.Errorf("hook not written before reload: %v", err)
	}
}

func TestTriggerErrorsNamePhase(t *testing.T) {
	root := t.TempDir()
	var calls []string
	if err := EnableTriggers(root, false, recordSystemctl(&calls, "enable")); err == nil || !strings.Contains(err.Error(), "enabling timer") {
		t.Fatalf("EnableTriggers err = %v, want enabling timer phase", err)
	}
	if err := DisableTriggers(root, recordSystemctl(&calls, "disable")); err == nil || !strings.Contains(err.Error(), "disabling timer") {
		t.Fatalf("DisableTriggers err = %v, want disabling timer phase", err)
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

func TestFactoryFailuresEmitSlogErrorCategories(t *testing.T) {
	t.Run("WriteContext failure", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "build_files"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		if err := WriteContext(dir, &manifest.Manifest{}, "base:latest", "dnf", ""); err == nil {
			t.Fatal("WriteContext = nil, want error")
		}
		if !strings.Contains(buf.String(), "phase=context.generate") || !strings.Contains(buf.String(), "error_category=context_generate_error") {
			t.Errorf("slog output = %q", buf.String())
		}
	})

	t.Run("ArmUupdHook failure", func(t *testing.T) {
		buf := captureSlog(t)
		var calls []string
		if err := ArmUupdHook(t.TempDir(), recordSystemctl(&calls, "daemon-reload")); err == nil {
			t.Fatal("ArmUupdHook = nil, want error")
		}
		if !strings.Contains(buf.String(), "phase=uupd.arm") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("slog output = %q", buf.String())
		}
	})

	t.Run("EnableTriggers and DisableTriggers failure", func(t *testing.T) {
		buf := captureSlog(t)
		var calls []string
		_ = EnableTriggers(t.TempDir(), false, recordSystemctl(&calls, "enable"))
		if !strings.Contains(buf.String(), "phase=triggers.enable") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("EnableTriggers slog output = %q", buf.String())
		}
		buf.Reset()
		_ = DisableTriggers(t.TempDir(), recordSystemctl(&calls, "disable"))
		if !strings.Contains(buf.String(), "phase=triggers.disable") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("DisableTriggers slog output = %q", buf.String())
		}
	})

	t.Run("InstallUnits and UpdateUnits failure", func(t *testing.T) {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "etc"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		_ = InstallUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", func() error { return nil })
		if !strings.Contains(buf.String(), "phase=units.reconcile") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("InstallUnits slog output = %q", buf.String())
		}
		buf.Reset()
		_ = UpdateUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", func() error { return nil })
		if !strings.Contains(buf.String(), "phase=units.reconcile") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("UpdateUnits slog output = %q", buf.String())
		}
	})
}
