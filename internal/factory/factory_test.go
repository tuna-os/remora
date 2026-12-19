package factory

import (
	"bytes"
	"errors"
	"io"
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

func rootOwnedStat(string) (uint32, os.FileMode, error) {
	return 0, 0o755, nil
}

func checkRootOwned(exe string) error {
	return CheckExecutableWith(exe, rootOwnedStat)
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
	err := InstallUnits(m, dir, root, exe, checkRootOwned, func() error {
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
	err := InstallUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", checkRootOwned, func() error {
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
	err := InstallUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", checkRootOwned, func() error {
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

func captureStderr(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	stderr := os.Stderr
	t.Cleanup(func() { os.Stderr = stderr })
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	fnErr := fn()
	os.Stderr = stderr
	_ = w.Close()
	out, readErr := io.ReadAll(r)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(out), fnErr
}

func TestUpdateUnitsSkipsWithoutQuadlet(t *testing.T) {
	for _, withTimer := range []bool{false, true} {
		root := t.TempDir()
		if withTimer {
			timerPath := filepath.Join(root, TimerPath)
			if err := os.MkdirAll(filepath.Dir(timerPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(timerPath, []byte("original-timer\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		reloads := 0
		warning, err := captureStderr(t, func() error {
			return UpdateUnits(&manifest.Manifest{}, "/tmp/other", root, "/usr/bin/remora", func(string) error { return nil }, func() error {
				reloads++
				return nil
			})
		})
		if err != nil {
			t.Fatalf("withTimer=%v: %v", withTimer, err)
		}
		if reloads != 0 {
			t.Errorf("withTimer=%v: reloads = %d, want 0", withTimer, reloads)
		}
		if warning != "" {
			t.Errorf("withTimer=%v: unexpected warning %q", withTimer, warning)
		}
		if _, err := os.Stat(filepath.Join(root, QuadletPath)); !os.IsNotExist(err) {
			t.Errorf("withTimer=%v: quadlet written without existing quadlet: %v", withTimer, err)
		}
		if withTimer {
			if got := readFile(t, filepath.Join(root, TimerPath)); got != "original-timer\n" {
				t.Errorf("timer modified when quadlet was absent: %q", got)
			}
		}
	}
}

func TestUpdateUnitsMatchesOwnerAndProtectsOthers(t *testing.T) {
	root := t.TempDir()
	hostDir := "/srv/remora"
	otherDir := "/tmp/other"
	exe := "/usr/bin/remora"

	reloads := 0
	reload := func() error {
		reloads++
		return nil
	}

	host := &manifest.Manifest{Image: "localhost/remora:v1", Schedule: "daily"}
	if err := InstallUnits(host, hostDir, root, exe, func(string) error { return nil }, reload); err != nil {
		t.Fatal(err)
	}
	wantQuadlet := Quadlet(host, hostDir, exe)
	wantTimer := Timer(host)

	// Another --dir leaves both units byte-identical, skips reload, and warns.
	other := &manifest.Manifest{Image: "localhost/remora:other", Schedule: "weekly"}
	warning, err := captureStderr(t, func() error {
		return UpdateUnits(other, otherDir, root, exe, func(string) error { return nil }, reload)
	})
	if err != nil {
		t.Fatal(err)
	}
	if reloads != 1 {
		t.Errorf("reloads = %d, want 1", reloads)
	}
	if got := readFile(t, filepath.Join(root, QuadletPath)); got != wantQuadlet {
		t.Errorf("quadlet changed:\n got %q\nwant %q", got, wantQuadlet)
	}
	if got := readFile(t, filepath.Join(root, TimerPath)); got != wantTimer {
		t.Errorf("timer changed:\n got %q\nwant %q", got, wantTimer)
	}
	for _, want := range []string{"remora:", hostDir, "remora --dir " + otherDir + " init"} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q missing %q", warning, want)
		}
	}

	// Same state directory (even uncleaned with trailing slash) updates units.
	hostUpdated := &manifest.Manifest{Image: "localhost/remora:v2", Schedule: "weekly"}
	warning, err = captureStderr(t, func() error {
		return UpdateUnits(hostUpdated, hostDir+"/", root, exe, func(string) error { return nil }, reload)
	})
	if err != nil {
		t.Fatal(err)
	}
	if warning != "" {
		t.Errorf("unexpected warning for matching dir: %q", warning)
	}
	if reloads != 2 {
		t.Errorf("reloads = %d, want 2", reloads)
	}
	if got := readFile(t, filepath.Join(root, TimerPath)); got != Timer(hostUpdated) {
		t.Errorf("timer not updated for matching dir:\n got %q\nwant %q", got, Timer(hostUpdated))
	}
}

func TestUpdateUnitsIgnoresQuadletWithoutWorkingDirAndErrorsOnUnreadable(t *testing.T) {
	root := t.TempDir()
	quadletPath := filepath.Join(root, QuadletPath)
	if err := os.MkdirAll(filepath.Dir(quadletPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const custom = "[Build]\nImageTag=localhost/custom:latest\n"
	if err := os.WriteFile(quadletPath, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	reloads := 0
	warning, err := captureStderr(t, func() error {
		return UpdateUnits(&manifest.Manifest{}, "/tmp/other", root, "/usr/bin/remora", func(string) error { return nil }, func() error {
			reloads++
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if reloads != 0 || warning != "" {
		t.Errorf("reloads=%d warning=%q, want 0 and empty", reloads, warning)
	}
	if got := readFile(t, quadletPath); got != custom {
		t.Errorf("custom quadlet modified: %q", got)
	}

	// Unreadable quadlet (directory in place of file) returns an error.
	badRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(badRoot, QuadletPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := UpdateUnits(&manifest.Manifest{}, "/tmp/other", badRoot, "/usr/bin/remora", func(string) error { return nil }, func() error {
		return nil
	}); err == nil {
		t.Fatal("expected error when quadlet path is a directory")
	}
}

type fakeMeta struct {
	uid  uint32
	mode os.FileMode
}

func mapStat(entries map[string]fakeMeta) PathStat {
	return func(path string) (uint32, os.FileMode, error) {
		m, ok := entries[path]
		if !ok {
			return 0, 0, os.ErrNotExist
		}
		return m.uid, m.mode, nil
	}
}

func TestCheckExecutableWith(t *testing.T) {
	cases := []struct {
		name      string
		exe       string
		entries   map[string]fakeMeta
		wantErr   bool
		wantParts []string
	}{
		{
			name: "root owned 0755 chain",
			exe:  "/usr/local/bin/remora",
			entries: map[string]fakeMeta{
				"/":                     {0, os.ModeDir | 0o555},
				"/usr":                  {0, os.ModeDir | 0o755},
				"/usr/local":            {0, os.ModeDir | 0o755},
				"/usr/local/bin":        {0, os.ModeDir | 0o755},
				"/usr/local/bin/remora": {0, 0o755},
			},
		},
		{
			name: "Debian root:staff 2775 directory allowed",
			exe:  "/usr/local/bin/remora",
			entries: map[string]fakeMeta{
				"/":                     {0, os.ModeDir | 0o755},
				"/usr":                  {0, os.ModeDir | 0o755},
				"/usr/local":            {0, os.ModeDir | os.ModeSetgid | 0o775},
				"/usr/local/bin":        {0, os.ModeDir | os.ModeSetgid | 0o775},
				"/usr/local/bin/remora": {0, 0o755},
			},
		},
		{
			name: "group-writable 0775 executable refused",
			exe:  "/usr/local/bin/remora",
			entries: map[string]fakeMeta{
				"/":                     {0, os.ModeDir | 0o755},
				"/usr":                  {0, os.ModeDir | 0o755},
				"/usr/local":            {0, os.ModeDir | 0o755},
				"/usr/local/bin":        {0, os.ModeDir | 0o755},
				"/usr/local/bin/remora": {0, 0o775},
			},
			wantErr:   true,
			wantParts: []string{"/usr/local/bin/remora", "group", supportedInstallCmd},
		},
		{
			name:      "empty path refused",
			exe:       "",
			wantErr:   true,
			wantParts: []string{supportedInstallCmd},
		},
		{
			name:      "relative path refused",
			exe:       "remora",
			wantErr:   true,
			wantParts: []string{"remora", supportedInstallCmd},
		},
		{
			name:      "root directory refused",
			exe:       "/",
			wantErr:   true,
			wantParts: []string{supportedInstallCmd},
		},
		{
			name: "directory executable refused",
			exe:  "/usr/local/bin",
			entries: map[string]fakeMeta{
				"/":              {0, os.ModeDir | 0o755},
				"/usr":           {0, os.ModeDir | 0o755},
				"/usr/local":     {0, os.ModeDir | 0o755},
				"/usr/local/bin": {0, os.ModeDir | 0o755},
			},
			wantErr:   true,
			wantParts: []string{"/usr/local/bin", supportedInstallCmd},
		},
		{
			name: "non-root executable refused",
			exe:  "/home/alice/Downloads/remora",
			entries: map[string]fakeMeta{
				"/":                            {0, os.ModeDir | 0o755},
				"/home":                        {0, os.ModeDir | 0o755},
				"/home/alice":                  {1000, os.ModeDir | 0o755},
				"/home/alice/Downloads":        {1000, os.ModeDir | 0o755},
				"/home/alice/Downloads/remora": {1000, 0o755},
			},
			wantErr:   true,
			wantParts: []string{"/home/alice/Downloads/remora", supportedInstallCmd},
		},
		{
			name: "world-writable executable refused",
			exe:  "/usr/local/bin/remora",
			entries: map[string]fakeMeta{
				"/":                     {0, os.ModeDir | 0o755},
				"/usr":                  {0, os.ModeDir | 0o755},
				"/usr/local":            {0, os.ModeDir | 0o755},
				"/usr/local/bin":        {0, os.ModeDir | 0o755},
				"/usr/local/bin/remora": {0, 0o757},
			},
			wantErr:   true,
			wantParts: []string{"/usr/local/bin/remora", supportedInstallCmd},
		},
		{
			name: "world-writable sticky parent dir (/tmp) refused",
			exe:  "/tmp/remora",
			entries: map[string]fakeMeta{
				"/":           {0, os.ModeDir | 0o755},
				"/tmp":        {0, os.ModeDir | os.ModeSticky | 0o777},
				"/tmp/remora": {0, 0o755},
			},
			wantErr:   true,
			wantParts: []string{"/tmp/remora", "/tmp", supportedInstallCmd},
		},
		{
			name: "non-root ancestor above root-owned dir refused",
			exe:  "/home/alice/rootdir/remora",
			entries: map[string]fakeMeta{
				"/":                          {0, os.ModeDir | 0o755},
				"/home":                      {0, os.ModeDir | 0o755},
				"/home/alice":                {1000, os.ModeDir | 0o755},
				"/home/alice/rootdir":        {0, os.ModeDir | 0o755},
				"/home/alice/rootdir/remora": {0, 0o755},
			},
			wantErr:   true,
			wantParts: []string{"/home/alice/rootdir/remora", "/home/alice", supportedInstallCmd},
		},
		{
			name: "world-writable ancestor above safe subdirs refused",
			exe:  "/opt/world/sub/remora",
			entries: map[string]fakeMeta{
				"/":                     {0, os.ModeDir | 0o755},
				"/opt":                  {0, os.ModeDir | 0o755},
				"/opt/world":            {0, os.ModeDir | 0o777},
				"/opt/world/sub":        {0, os.ModeDir | 0o755},
				"/opt/world/sub/remora": {0, 0o755},
			},
			wantErr:   true,
			wantParts: []string{"/opt/world/sub/remora", "/opt/world", supportedInstallCmd},
		},
		{
			name: "non-root root dir refused",
			exe:  "/usr/local/bin/remora",
			entries: map[string]fakeMeta{
				"/":                     {1000, os.ModeDir | 0o755},
				"/usr":                  {0, os.ModeDir | 0o755},
				"/usr/local":            {0, os.ModeDir | 0o755},
				"/usr/local/bin":        {0, os.ModeDir | 0o755},
				"/usr/local/bin/remora": {0, 0o755},
			},
			wantErr:   true,
			wantParts: []string{"/usr/local/bin/remora", "/", supportedInstallCmd},
		},
		{
			name:      "missing executable refused",
			exe:       "/usr/local/bin/remora",
			entries:   map[string]fakeMeta{},
			wantErr:   true,
			wantParts: []string{"/usr/local/bin/remora", supportedInstallCmd},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := CheckExecutableWith(c.exe, mapStat(c.entries))
			if (err != nil) != c.wantErr {
				t.Fatalf("CheckExecutableWith(%q) = %v, wantErr %v", c.exe, err, c.wantErr)
			}
			if err == nil {
				return
			}
			for _, part := range c.wantParts {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error %q missing %q", err.Error(), part)
				}
			}
		})
	}
}

func TestCheckExecutableSymlinks(t *testing.T) {
	t.Run("bootc /usr/local symlink to root:staff 2775 accepted", func(t *testing.T) {
		lstat := mapStat(map[string]fakeMeta{
			"/":                        {0, os.ModeDir | 0o555},
			"/usr":                     {0, os.ModeDir | 0o755},
			"/usr/local":               {0, os.ModeSymlink | 0o777},
			"/usr/local/bin":           {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin/remora":    {0, 0o755},
			"/var":                     {0, os.ModeDir | 0o755},
			"/var/usrlocal":            {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/var/usrlocal/bin":        {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/var/usrlocal/bin/remora": {0, 0o755},
		})
		stat := mapStat(map[string]fakeMeta{
			"/":                        {0, os.ModeDir | 0o555},
			"/usr":                     {0, os.ModeDir | 0o755},
			"/usr/local":               {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin":           {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin/remora":    {0, 0o755},
			"/var":                     {0, os.ModeDir | 0o755},
			"/var/usrlocal":            {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/var/usrlocal/bin":        {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/var/usrlocal/bin/remora": {0, 0o755},
		})
		eval := func(string) (string, error) { return "/var/usrlocal/bin/remora", nil }
		if err := checkExecutable("/usr/local/bin/remora", lstat, stat, eval); err != nil {
			t.Fatalf("unexpected error for bootc symlink layout: %v", err)
		}
	})

	t.Run("root-owned symlink pointing into user home refused", func(t *testing.T) {
		entries := map[string]fakeMeta{
			"/":                          {0, os.ModeDir | 0o755},
			"/usr":                       {0, os.ModeDir | 0o755},
			"/usr/local":                 {0, os.ModeDir | 0o755},
			"/usr/local/bin":             {0, os.ModeDir | 0o755},
			"/usr/local/bin/remora":      {0, os.ModeSymlink | 0o777},
			"/home":                      {0, os.ModeDir | 0o755},
			"/home/alice":                {1000, os.ModeDir | 0o755},
			"/home/alice/rootdir":        {0, os.ModeDir | 0o755},
			"/home/alice/rootdir/remora": {0, 0o755},
		}
		statEntries := map[string]fakeMeta{}
		for k, v := range entries {
			statEntries[k] = v
		}
		statEntries["/usr/local/bin/remora"] = fakeMeta{0, 0o755}
		eval := func(string) (string, error) { return "/home/alice/rootdir/remora", nil }
		err := checkExecutable("/usr/local/bin/remora", mapStat(entries), mapStat(statEntries), eval)
		if err == nil {
			t.Fatal("expected error for symlink targeting user home directory")
		}
		if !strings.Contains(err.Error(), "/home/alice") {
			t.Errorf("error %q should name offending ancestor /home/alice", err.Error())
		}
	})

	t.Run("non-root symlink inside root:staff dir refused", func(t *testing.T) {
		lstat := mapStat(map[string]fakeMeta{
			"/":                     {0, os.ModeDir | 0o755},
			"/usr":                  {0, os.ModeDir | 0o755},
			"/usr/local":            {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin":        {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin/remora": {1000, os.ModeSymlink | 0o777},
		})
		stat := mapStat(map[string]fakeMeta{
			"/":                     {0, os.ModeDir | 0o755},
			"/usr":                  {0, os.ModeDir | 0o755},
			"/usr/local":            {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin":        {0, os.ModeDir | os.ModeSetgid | 0o775},
			"/usr/local/bin/remora": {0, 0o755},
		})
		eval := func(string) (string, error) { return "/usr/bin/remora", nil }
		if err := checkExecutable("/usr/local/bin/remora", lstat, stat, eval); err == nil {
			t.Fatal("expected error for non-root symlink")
		}
	})
}

func TestCheckExecutableRealFS(t *testing.T) {
	if err := CheckExecutable("/nonexistent-remora-path/remora"); err == nil {
		t.Fatal("expected error for nonexistent path")
	}
	if os.Getuid() == 0 {
		return
	}
	bin := filepath.Join(t.TempDir(), "remora")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err := CheckExecutable(bin)
	if err == nil {
		t.Fatalf("CheckExecutable(%q) succeeded as uid %d, want refusal", bin, os.Getuid())
	}
	if !strings.Contains(err.Error(), supportedInstallCmd) {
		t.Errorf("error %q missing %q", err.Error(), supportedInstallCmd)
	}
}

func TestInstallUnitsRefusesUntrustedExecutableAndKeepsExisting(t *testing.T) {
	root := t.TempDir()
	quadletPath := filepath.Join(root, QuadletPath)
	timerPath := filepath.Join(root, TimerPath)
	for p, body := range map[string]string{
		quadletPath: "existing-quadlet\n",
		timerPath:   "existing-timer\n",
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	reloaded := false
	deny := func(exe string) error {
		return CheckExecutableWith(exe, mapStat(map[string]fakeMeta{
			"/":                  {0, os.ModeDir | 0o755},
			"/home":              {0, os.ModeDir | 0o755},
			"/home/alice":        {1000, os.ModeDir | 0o755},
			"/home/alice/remora": {1000, 0o755},
		}))
	}
	err := InstallUnits(&manifest.Manifest{Image: "localhost/changed:latest"}, "/etc/remora", root, "/home/alice/remora", deny, func() error {
		reloaded = true
		return nil
	})
	if err == nil {
		t.Fatal("InstallUnits = nil, want error for untrusted executable")
	}
	if !strings.Contains(err.Error(), "/home/alice/remora") || !strings.Contains(err.Error(), supportedInstallCmd) {
		t.Errorf("error %q should name executable path and install command", err.Error())
	}
	if reloaded {
		t.Error("reload must not be called when executable check fails")
	}
	if got := readFile(t, quadletPath); got != "existing-quadlet\n" {
		t.Errorf("quadlet modified on refusal: got %q", got)
	}
	if got := readFile(t, timerPath); got != "existing-timer\n" {
		t.Errorf("timer modified on refusal: got %q", got)
	}
}

func TestUpdateUnitsSkipsCheckWhenUninstalledAndRefusesWhenInstalled(t *testing.T) {
	deny := func(exe string) error {
		return CheckExecutableWith(exe, mapStat(map[string]fakeMeta{
			"/":                  {0, os.ModeDir | 0o755},
			"/home":              {0, os.ModeDir | 0o755},
			"/home/alice":        {1000, os.ModeDir | 0o755},
			"/home/alice/remora": {1000, 0o755},
		}))
	}

	// No units installed under root: unprivileged `generate --dir <tmp>` skips unit writes and check.
	emptyRoot := t.TempDir()
	reloaded := false
	if err := UpdateUnits(&manifest.Manifest{}, "/tmp/work", emptyRoot, "/home/alice/remora", deny, func() error {
		reloaded = true
		return nil
	}); err != nil {
		t.Fatalf("UpdateUnits with no installed units = %v, want nil", err)
	}
	if reloaded {
		t.Error("reload called when no units were installed")
	}

	// Units installed under root: UpdateUnits refuses untrusted executable and leaves units intact.
	installedRoot := t.TempDir()
	quadletPath := filepath.Join(installedRoot, QuadletPath)
	if err := os.MkdirAll(filepath.Dir(quadletPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(quadletPath, []byte("existing-quadlet\nSetWorkingDirectory=/tmp/work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := UpdateUnits(&manifest.Manifest{}, "/tmp/work", installedRoot, "/home/alice/remora", deny, func() error {
		reloaded = true
		return nil
	})
	if err == nil {
		t.Fatal("UpdateUnits with installed units and untrusted exe = nil, want error")
	}
	if reloaded {
		t.Error("reload called when UpdateUnits refused untrusted executable")
	}
	if got := readFile(t, quadletPath); got != "existing-quadlet\nSetWorkingDirectory=/tmp/work\n" {
		t.Errorf("quadlet modified on refusal: got %q", got)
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
		_ = InstallUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		if !strings.Contains(buf.String(), "phase=units.reconcile") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("InstallUnits slog output = %q", buf.String())
		}
		buf.Reset()
		_ = UpdateUnits(&manifest.Manifest{}, "/srv/remora", root, "/usr/bin/remora", func(string) error { return nil }, func() error { return nil })
		if !strings.Contains(buf.String(), "phase=units.reconcile") || !strings.Contains(buf.String(), "error_category=systemd_error") {
			t.Errorf("UpdateUnits slog output = %q", buf.String())
		}
	})
}
