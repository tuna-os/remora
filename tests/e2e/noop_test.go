package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The digest query answers "old" until the rebuild has run, and the image has
// one layer, and so an ID, that the rebuild changes. With SAME_IMAGE only the
// manifest digest changes. The booted digest is sha256:staged; KEPT_DIGEST is
// the one the rebuilt image still records. STAGED_AGAIN stages a deployment.
const noopPodman = `l=aaaa; t=1; d=sha256:old; r=sha256:staged
if [ -e "$WORK_DIR/rebuilt" ]; then
    d=sha256:new; t=2; r=${KEPT_DIGEST-sha256:staged}; [ -n "$SAME_IMAGE" ] || l=bbbb
fi
case "$*" in
--version) echo "podman version 5.0.0" ;;
"image inspect --format {{.Id}}"*) echo "$l" ;;
"image inspect"*) pad=$(printf '%0300d' 0)
    echo "[{\"Id\":\"$l\",\"Digest\":\"$d\",\"RepoDigests\":[\"localhost/remora@$d\",\"localhost/remora@$r\"],\"Config\":{\"Labels\":{\"long\":\"$pad-$t\"}},\"History\":[{\"created_by\":\"base\"},{\"created_by\":\"RUN dnf -y install htop\"}],\"RootFS\":{\"Layers\":[\"sha256:base\",\"sha256:$l\"]}}]" ;;
*) echo "$d" ;;
esac`

// The manifest names another config after the rebuild.
const noopSkopeo = `c=old; [ ! -e "$WORK_DIR/rebuilt" ] || c=new
echo "{\"schemaVersion\":2,\"config\":{\"digest\":\"sha256:cfg-$c\"}}"`

// Two stages, with long RUN heredocs and much output between the steps.
const noopJournal = `pad=$(printf '%0300d' 0)
for i in $(seq 100); do echo "noise 100% $i $pad"; done
echo '[1/2] STEP 1/3: FROM scratch AS ctx'
echo '[1/2] STEP 2/3: COPY build_files /build_files'
echo '--> Using cache 1111'
echo '[1/2] STEP 3/3: COPY system_files /system_files'
echo '--> 2222'
echo "[2/2] STEP 1/5: FROM quay.io/fedora/fedora-bootc@sha256:$pad"
for i in 2 3 4 5; do
    echo "[2/2] STEP $i/5: RUN --mount=type=bind,from=ctx,source=/,target=/ctx --mount=type=tmpfs,dst=/tmp set -eu"
    for j in $(seq 50); do echo "heredoc $j $pad"; done
    if [ $i = 2 ]; then echo '--> Using cache 3333'; else echo "--> 444$i"; fi
done
for i in $(seq 100); do echo "later $i $pad"; done`

// runNoop records the context as on the first boot, applies change to it, then
// runs the no-op check.
func runNoop(t *testing.T, change string, env ...string) (stderr string, err error) {
	t.Helper()
	ctx := t.TempDir()
	for name, body := range map[string]string{"base": "base@sha256:1\n", "system_files/etc/marker": "one\n"} {
		path := filepath.Join(ctx, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env = append(env, inActions, "CONTEXT_DIR="+ctx, "CONTEXT_STATE="+filepath.Join(t.TempDir(), "state/context"))
	old, oldPodman := noisyStubs["remora"], noisyStubs["podman"]
	t.Cleanup(func() { noisyStubs["remora"], noisyStubs["podman"] = old, oldPodman })
	noisyStubs["podman"] = noopPodman
	noisyStubs["skopeo"] = noopSkopeo
	t.Cleanup(func() { delete(noisyStubs, "skopeo") })
	noisyStubs["remora"] = `[ "$1" != build ] || : >"$WORK_DIR/rebuilt"; ` + old
	oldBootc := noisyStubs["bootc"]
	t.Cleanup(func() { noisyStubs["bootc"] = oldBootc })
	noisyStubs["bootc"] = `[ -n "$STAGED_AGAIN" ] && [ -e "$WORK_DIR/rebuilt" ] || BOOTED_ONLY=1
` + oldBootc
	_, stderr, err = runVerify(t, "", "record_context_state\n"+change+"\nverify_noop", env...)
	return stderr, err
}

func TestFailedNoopCheckReportsContextAndCache(t *testing.T) {
	stubJournal(t, noopJournal)
	stderr, err := runNoop(t, `echo two >"$CONTEXT_DIR/system_files/etc/marker"; : >"$CONTEXT_DIR/added"`)
	if err == nil {
		t.Fatal("want a failure")
	}
	msg := annotation(t, stderr)
	wantAll(t, msg, `test "$id_before" = "$id_after"`,
		"digest before: sha256:old\ndigest after:  sha256:new\n",
		"~ system_files/etc/marker", "sha256=", "+ added",
		"[1/2] 2/3: COPY build_files /build_files: Using cache",
		"[1/2] 3/3: COPY system_files /system_files: no cache",
		"[2/2] 2/5: RUN set -eu: Using cache",
		"[2/2] 5/5: RUN set -eu: no cache",
		"layer 2: aaaa -> bbbb RUN dnf -y install htop")
	block := strings.Index(msg, "--- no-op rebuild diagnostics")
	if state := strings.Index(msg, "--- check.err"); block < 0 || state < block {
		t.Errorf("the diagnostics must come before check.err:\n%s", msg)
	}
	// The job log ends with the same block, then die's line.
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	wantAll(t, strings.Join(lines[max(0, len(lines)-5):], "\n"), "layer 2: ", "[e2e ERROR] no-op rebuild check failed")
}

// Unchanged layers and cache hits leave the manifest and config to explain a
// new digest.
func TestFailedNoopCheckReportsImageDifferences(t *testing.T) {
	stubJournal(t, noopJournal)
	stderr, _ := runNoop(t, `for i in $(seq 200); do : >"$CONTEXT_DIR/added-$i"; done`)
	wantAll(t, annotation(t, stderr),
		"manifest.config.digest: sha256:cfg-old -> sha256:cfg-new",
		"inspect.Id: aaaa -> bbbb",
		// A long value is shown where it differs.
		"000-1 -> ", "000-2\n",
		"[2/2] 2/5: RUN set -eu: Using cache 3333")
}

// Many changed files must not push the cache lines out of the annotation.
func TestNoopDiagnosticsAreCapped(t *testing.T) {
	stubJournal(t, noopJournal)
	stderr, _ := runNoop(t, `for i in $(seq 200); do : >"$CONTEXT_DIR/added-%-$i"; done`)
	wantAll(t, annotation(t, stderr), "more lines)", "[2/2] 5/5: RUN set -eu: no cache", "layer 2: aaaa -> bbbb")
}

func TestNoopUnchangedContextIsSaid(t *testing.T) {
	stderr, _ := runNoop(t, "")
	wantAll(t, annotation(t, stderr), "\ncontext unchanged\n")
}

func TestNoopDiagnosticsFailureKeepsTheReport(t *testing.T) {
	stubJournal(t, "exit 1")
	stderr, err := runNoop(t, `rm "$CONTEXT_STATE"`)
	if err == nil {
		t.Fatal("want a failure")
	}
	wantAll(t, annotation(t, stderr), "no-op rebuild check failed", `test "$id_before" = "$id_after"`,
		"context: could not compare", "no STEP lines", "layers: could not compare", "image: could not compare")
}

// A rewritten manifest changes the digest of the same image.
func TestNoopPassesWhenOnlyTheManifestDigestChanges(t *testing.T) {
	stderr, err := runNoop(t, "", "SAME_IMAGE=1")
	if err != nil || strings.Contains(stderr, "::error") {
		t.Errorf("err = %v, want a pass:\n%s", err, stderr)
	}
}

func TestNoopFailures(t *testing.T) {
	for name, tc := range map[string]struct{ env, failed string }{
		"image ID changed":   {"SAME_IMAGE=", `test "$id_before" = "$id_after"`},
		"booted digest gone": {"KEPT_DIGEST=sha256:other", `jq -e --arg booted "$booted_digest"`},
		"deployment staged":  {"STAGED_AGAIN=1", `jq -e '.status.staged == null'`},
	} {
		t.Run(name, func(t *testing.T) {
			stderr, err := runNoop(t, "", "SAME_IMAGE=1", tc.env)
			if err == nil {
				t.Fatal("want a failure")
			}
			wantAll(t, annotation(t, stderr), tc.failed,
				"--- no-op rebuild diagnostics", "digest before: sha256:old\ndigest after:  sha256:new\n")
		})
	}
}

// The boot-time rebuild must not leave a deployment staged. When it does, the
// report has to say what was staged over what, and what the build changed.
func TestStagedAfterBootReportsDigestsAndCache(t *testing.T) {
	stubJournal(t, noopJournal)
	old := noisyStubs["bootc"]
	t.Cleanup(func() { noisyStubs["bootc"] = old })
	noisyStubs["bootc"] = strings.Replace(old, `s=$d;`, `s=$(echo "$d" | sed "s/sha256:staged/sha256:rebuilt/g");`, 1)
	_, stderr, err := runVerify(t, "sha256:rebuilt",
		"record_context_state\nverify_booted htop sha256:staged", inActions, "CONTEXT_DIR="+t.TempDir(),
		"CONTEXT_STATE="+filepath.Join(t.TempDir(), "state"))
	if err == nil {
		t.Fatal("want a failure")
	}
	wantAll(t, annotation(t, stderr), ".status.staged == null",
		"digest before: sha256:staged\ndigest after:  sha256:rebuilt\n",
		"[2/2] 2/5: RUN set -eu: Using cache", "[2/2] 5/5: RUN set -eu: no cache",
		"no switching, no-op, hold or error line in remora-build.service")
}
