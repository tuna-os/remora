package resolve

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestForKnownPackageManagers(t *testing.T) {
	for _, pm := range []string{"dnf", "apt"} {
		if _, ok := For(pm); !ok {
			t.Errorf("%s should have a resolver", pm)
		}
	}
	// The rest install from the spec list until they grow a resolver;
	// claiming one that does not exist would emit a COPY for a missing file.
	for _, pm := range []string{"zypper", "pacman", "portage", "apk", "nonsense"} {
		if _, ok := For(pm); ok {
			t.Errorf("%s unexpectedly reports a resolver", pm)
		}
	}
}

func TestPath(t *testing.T) {
	if got, want := Path("/etc/remora"), filepath.Join("/etc/remora", LockFile); got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
}

// Clear is what stops a lockfile from outliving the resolver that produced
// it. If the resolver stops being available and a stale lockfile survives,
// the build would pin an old package set indefinitely.
func TestClearRemovesStaleLockfile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(Path(dir), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Clear(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(Path(dir)); !os.IsNotExist(err) {
		t.Fatalf("lockfile survived Clear: %v", err)
	}
}

// Clearing when there is nothing to clear is the common case — it runs on
// every generate for package managers without a resolver.
func TestClearMissingIsNotAnError(t *testing.T) {
	if err := Clear(t.TempDir()); err != nil {
		t.Fatalf("Clear on a dir with no lockfile: %v", err)
	}
}

// Resolving nothing is a caller bug, not a silent no-op that would leave a
// previous lockfile in place.
func TestResolveRejectsEmptyPackageList(t *testing.T) {
	r, _ := For("dnf")
	err := r.Resolve("base@sha256:abc", t.TempDir(), nil)
	if err == nil || !strings.Contains(err.Error(), "no packages to resolve") {
		t.Fatalf("Resolve(nil) = %v, want the empty package list error", err)
	}
}

func TestResolverName(t *testing.T) {
	r, _ := For("dnf")
	if r.Name() == "" {
		t.Error("resolver must have a user-facing name")
	}
}

// writeAtomic is what Resolve uses to publish the lockfile; an interrupted
// resolution must never leave a half-written file where a build would COPY
// it in.
func TestWriteAtomicCreatesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.yaml")
	if err := writeAtomic(path, []byte("content")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "content" {
		t.Errorf("wrote %q, want %q", got, "content")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temp file survived writeAtomic: %v", err)
	}
}

func TestWriteAtomicOverwritesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "out.yaml")
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(path, []byte("fresh")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "fresh" {
		t.Errorf("got %q, want %q", got, "fresh")
	}
}

// Available must not attempt to run podman at all when podman is not on
// PATH — the common case on a system without the tool installed.
func TestDnfResolverAvailable_NoPodman(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	if (dnfResolver{}).Available("base@sha256:abc") {
		t.Error("Available with no podman on PATH: want false")
	}
}

// When podman is present but the base image lacks dnf5's manifest plugin,
// Available must report false rather than erroring — callers fall back to
// the plain install path.
func TestDnfResolverAvailable_PodmanProbeFails(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	if (dnfResolver{}).Available("base@sha256:abc") {
		t.Error("Available with a failing probe: want false")
	}
}

func TestDnfResolverAvailable_PodmanProbeSucceeds(t *testing.T) {
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	if !(dnfResolver{}).Available("base@sha256:abc") {
		t.Error("Available with a successful probe: want true")
	}
}

// A failed publish must be reported, or the build would COPY a lockfile that
// was never written, and must not leave its temp file in the state dir.
func TestWriteAtomicReportsRenameFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "out.yaml")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(path, []byte("content")); err == nil {
		t.Error("writeAtomic onto a directory = nil, want error")
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Errorf("temp file survived a failed writeAtomic: %v", err)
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

func TestDnfResolverErrorsEmitSlogCategory(t *testing.T) {
	t.Run("empty packages", func(t *testing.T) {
		buf := captureSlog(t)
		r, _ := For("dnf")
		if err := r.Resolve("base@sha256:abc", t.TempDir(), nil); err == nil {
			t.Fatal("Resolve(nil) = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=lock.resolve") || !strings.Contains(out, "error_category=lock_resolve_error") {
			t.Errorf("slog output = %q", out)
		}
	})

	t.Run("podman or cache setup failure", func(t *testing.T) {
		binDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(binDir, "podman"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir)
		buf := captureSlog(t)
		r, _ := For("dnf")
		if err := r.Resolve("base@sha256:abc", t.TempDir(), []string{"htop"}); err == nil {
			t.Fatal("Resolve with failing podman = nil, want error")
		}
		out := buf.String()
		if !strings.Contains(out, "phase=lock.resolve") || !strings.Contains(out, "error_category=lock_resolve_error") {
			t.Errorf("slog output = %q", out)
		}
	})
}
