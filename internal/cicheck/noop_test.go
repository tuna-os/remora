// Package cicheck tests the shell logic embedded in the CI workflows.
//
// It is a test-only package, like internal/doccheck.
package cicheck

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// stubs stand in for the tools the no-op rebuild steps call. The second
// `podman build` moves the image to $ID2, and to a new manifest digest that
// RepoDigests lists next to $KEPT.
var stubs = map[string]string{
	"sudo": `exec "$@"`,
	"go": `cat > remora <<'STUB'
#!/bin/sh
dir=$(eval echo \${$#})
base=$(sed -n 's/^base: //p' "$dir/remora.yaml")
echo pin > "$dir/base"
echo htop=1 > "$dir/remora.lock.yaml"
printf 'FROM %s@sha256:0\nCOPY remora.lock.yaml /run/remora/remora.lock.yaml\n' "$base" > "$dir/Containerfile"
STUB
chmod +x remora`,
	"podman": `case "$*" in
build*) echo >> builds ;;
*inspect*)
    n=$(wc -l < builds)
    id=id1 digest=sha256:one repo=
    if [ "$n" -gt 1 ]; then id=$ID2 digest=sha256:two repo="repo@$KEPT repo@sha256:two"; fi
    case "$*" in
    *RepoDigests*) echo "$digest $repo" ;;
    *.Id*) echo "$id" ;;
    *) echo "$digest" ;;
    esac ;;
esac`,
}

func TestNoopRebuildSteps(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct{ Name, Run string }
		}
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	for name, body := range stubs {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name, id2, kept string
		pass            bool
	}{
		{"manifest rewritten", "id1", "sha256:one", true},
		{"image changed", "id2", "sha256:one", false},
		{"first digest lost", "id1", "sha256:other", false},
	}
	for _, job := range []string{"build", "build-apt"} {
		var script string
		for _, step := range workflow.Jobs[job].Steps {
			if strings.Contains(step.Name, "no-op rebuild") {
				script = step.Run
			}
		}
		if script == "" {
			t.Fatalf("job %s has no no-op rebuild step", job)
		}
		for _, tc := range cases {
			t.Run(job+"/"+tc.name, func(t *testing.T) {
				cmd := exec.Command("bash", "-c", script)
				cmd.Dir = t.TempDir()
				cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "ID2="+tc.id2, "KEPT="+tc.kept)
				out, err := cmd.CombinedOutput()
				if (err == nil) != tc.pass {
					t.Errorf("pass = %v, want %v:\n%s", err == nil, tc.pass, out)
				}
			})
		}
	}
}
