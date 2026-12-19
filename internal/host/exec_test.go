package host

// Tests for the exec-backed host helpers:
// UupdPresent and Systemctl. osReleaseID is covered through /etc/os-release
// reads only where the environment permits; the pure detectPM logic is
// already tested in host_test.go.

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// putOnPath writes an executable stub to a temp dir and prepends it to PATH.
func putOnPath(t *testing.T, name, script string) string {
	t.Helper()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	return binDir
}

func TestUupdPresent_WhenInstalled(t *testing.T) {
	putOnPath(t, "systemctl", "#!/bin/sh\nexit 0\n")
	if !UupdPresent() {
		t.Error("UupdPresent with systemctl success: want true")
	}
}

func TestUupdPresent_WhenMissing(t *testing.T) {
	putOnPath(t, "systemctl", "#!/bin/sh\nexit 1\n")
	if UupdPresent() {
		t.Error("UupdPresent with systemctl failure: want false")
	}
}

func TestSystemctl_Success(t *testing.T) {
	binDir := putOnPath(t, "systemctl", "#!/bin/sh\nexit 0\n")
	logPath := filepath.Join(binDir, "systemctl.log")
	if err := os.WriteFile(logPath, []byte("#!/bin/sh\necho \"$@\" > \""+logPath+"\"\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := Systemctl("daemon-reload"); err != nil {
		t.Fatalf("Systemctl: %v", err)
	}
}

func TestSystemctl_Error(t *testing.T) {
	putOnPath(t, "systemctl", "#!/bin/sh\nexit 1\n")
	err := Systemctl("start", "remora-build.timer")
	if err == nil || !strings.Contains(err.Error(), "systemctl start") {
		t.Fatalf("Systemctl with failing systemctl = %v, want systemctl start phase", err)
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

func TestDetectPMAndSystemctlEmitSlogEvents(t *testing.T) {
	t.Run("DetectPM success", func(t *testing.T) {
		putOnPath(t, "dnf", "#!/bin/sh\nexit 0\n")
		buf := captureSlog(t)
		pm, err := DetectPM()
		if err != nil {
			t.Fatalf("DetectPM() = %v", err)
		}
		if pm != "dnf" {
			t.Fatalf("DetectPM() = %q, want dnf", pm)
		}
		out := buf.String()
		for _, want := range []string{"phase=pm.detect", "pm=dnf", "duration_ms="} {
			if !strings.Contains(out, want) {
				t.Errorf("slog output missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("Systemctl error category", func(t *testing.T) {
		putOnPath(t, "systemctl", "#!/bin/sh\nexit 1\n")
		buf := captureSlog(t)
		if err := Systemctl("start", "remora-build.timer"); err == nil {
			t.Fatal("Systemctl = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=systemd") || !strings.Contains(out, "error_category=systemd_error") {
			t.Errorf("slog output = %q", out)
		}
	})
}
