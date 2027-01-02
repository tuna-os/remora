package resolve

import (
	"os"
	"path/filepath"
	"testing"
)

// The stub plays the container: it writes the lockfile into the directory
// mounted at /out.
func TestResolveTrialWritesLockfile(t *testing.T) {
	bin := t.TempDir()
	stub := `#!/bin/sh
for a in "$@"; do case "$a" in *:/out:Z) out=${a%:/out:Z} ;; esac; done
echo htop-0:3.4.0-1.fc43.x86_64 > "$out/remora.lock.txt"
`
	if err := os.WriteFile(filepath.Join(bin, "podman"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	dir := t.TempDir()
	if err := resolveTrial("base", dir, t.TempDir(), []string{"htop"}); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, TrialLockFile))
	if err != nil || string(got) != "htop-0:3.4.0-1.fc43.x86_64\n" {
		t.Fatalf("lockfile = %q, %v", got, err)
	}
	if err := Clear(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, TrialLockFile)); !os.IsNotExist(err) {
		t.Errorf("Clear left the trial lockfile: %v", err)
	}
}

func TestResolveTrialNeedsPackages(t *testing.T) {
	if err := resolveTrial("base", t.TempDir(), t.TempDir(), nil); err == nil {
		t.Fatal("expected an error")
	}
}
