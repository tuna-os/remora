package manifest

// Tests for the Load/Save error paths and defaults that were uncovered:
// missing manifest, malformed YAML, Save with an invalid manifest, and
// the ImageTag/OnCalendar defaults.

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tuna-os/remora/internal/pkgmgr"
)

func TestLoad_MissingFile(t *testing.T) {
	_, err := Load(t.TempDir())
	if err == nil {
		t.Fatal("Load of missing manifest: expected error")
	}
}

func TestLoad_MalformedYAML(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "remora.yaml"), []byte("packages: [unclosed"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil {
		t.Fatal("Load of malformed YAML: expected error")
	}
	if !strings.Contains(err.Error(), "parsing") {
		t.Errorf("error = %v, want parsing context", err)
	}
}

func TestLoad_InvalidManifestRejected(t *testing.T) {
	dir := t.TempDir()
	// Shell metachars in a package name must be rejected at load time.
	if err := os.WriteFile(filepath.Join(dir, "remora.yaml"),
		[]byte("packages:\n  - 'vim; rm -rf /'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Load(dir)
	if err == nil {
		t.Fatal("Load of invalid manifest: expected validation error")
	}
}

func TestSave_InvalidManifest(t *testing.T) {
	m := &Manifest{Packages: []string{"vim; rm -rf /"}}
	if err := m.Save(t.TempDir()); err == nil {
		t.Fatal("Save of invalid manifest: expected error")
	}
}

func TestImageTag_Default(t *testing.T) {
	m := &Manifest{}
	if got := m.ImageTag(); got != "localhost/remora:latest" {
		t.Errorf("ImageTag() default = %q", got)
	}
}

func TestImageTag_Custom(t *testing.T) {
	m := &Manifest{Image: "localhost/myhost:dev"}
	if got := m.ImageTag(); got != "localhost/myhost:dev" {
		t.Errorf("ImageTag() = %q", got)
	}
}

func TestOnCalendar_DefaultAndCustom(t *testing.T) {
	if got := (&Manifest{}).OnCalendar(); got != "*-*-* 04:00:00" {
		t.Errorf("OnCalendar() default = %q", got)
	}
	if got := (&Manifest{Schedule: "daily"}).OnCalendar(); got != "daily" {
		t.Errorf("OnCalendar() custom = %q", got)
	}
}

// Every family internal/pkgmgr names must be accepted as package_manager,
// and the empty value still means auto-detect.
func TestValidateAcceptsEveryFamily(t *testing.T) {
	for _, f := range append([]string{""}, pkgmgr.Families()...) {
		m := &Manifest{PackageManager: f}
		if err := m.Validate(); err != nil {
			t.Errorf("package_manager %q rejected: %v", f, err)
		}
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

func TestLoadSaveAndSaveBaseEmitErrorCategories(t *testing.T) {
	t.Run("load missing", func(t *testing.T) {
		buf := captureSlog(t)
		if _, err := Load(t.TempDir()); err == nil {
			t.Fatal("Load missing = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=manifest.load") || !strings.Contains(out, "error_category=manifest_read_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("load malformed yaml", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "remora.yaml"), []byte("packages: [unclosed"), 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		if _, err := Load(dir); err == nil {
			t.Fatal("Load malformed = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=manifest.load") || !strings.Contains(out, "error_category=manifest_parse_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("load validation error", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "remora.yaml"), []byte("packages:\n  - 'vim; rm -rf /'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		if _, err := Load(dir); err == nil {
			t.Fatal("Load invalid = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=manifest.load") || !strings.Contains(out, "error_category=manifest_validation_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("save validation error", func(t *testing.T) {
		buf := captureSlog(t)
		m := &Manifest{Packages: []string{"vim; rm -rf /"}}
		if err := m.Save(t.TempDir()); err == nil {
			t.Fatal("Save invalid = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=manifest.save") || !strings.Contains(out, "error_category=manifest_validation_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("save base write error", func(t *testing.T) {
		blocker := filepath.Join(t.TempDir(), "not-a-dir")
		if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		buf := captureSlog(t)
		if err := SaveBase(blocker, "quay.io/fedora/fedora-bootc@sha256:abc"); err == nil {
			t.Fatal("SaveBase on file path = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=base.pin") || !strings.Contains(out, "error_category=state_write_error") {
			t.Errorf("slog output = %q", out)
		}
	})
}
