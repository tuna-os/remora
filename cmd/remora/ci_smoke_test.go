package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
)

// The lockfile smoke step in ci.yml must fail when a generated Containerfile
// still references remora.lock.yaml. This runs the step's real script against a
// stub ./remora, the way GitHub runs it (bash -e).
func TestCILockfileSmokeRejectsStaleReference(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		Jobs map[string]struct {
			Steps []struct{ Name, Run string }
		}
	}
	if err := yaml.Unmarshal(raw, &wf); err != nil {
		t.Fatal(err)
	}
	var script string
	for _, s := range wf.Jobs["test"].Steps {
		if s.Name == "Smoke the lockfile invariants without a container runtime" {
			script = s.Run
		}
	}
	if script == "" {
		t.Fatal("lockfile smoke step not found in ci.yml")
	}

	// $3 is the project dir in `remora generate --dir D`.
	const stub = `#!/bin/sh
rm -f "$3/remora.lock.yaml"
printf 'dnf -y install\napt-get install -y\n' > "$3/Containerfile"
if grep -q "package_manager: $STALE" "$3/remora.yaml"; then
	echo 'COPY remora.lock.yaml /run/remora/' >> "$3/Containerfile"
fi
`
	for stale, wantFail := range map[string]bool{"none": false, "dnf": true, "apt": true} {
		t.Run(stale, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "remora"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-e", "-c", script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "STALE="+stale, "TMPDIR="+dir)
			out, err := cmd.CombinedOutput()
			if (err != nil) != wantFail {
				t.Fatalf("step error = %v, want failure %v\n%s", err, wantFail, out)
			}
		})
	}
}
