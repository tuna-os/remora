package resolve

import (
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// NixLsRemote runs `git ls-remote`; a var so tests never touch the network.
var NixLsRemote = func(args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"ls-remote"}, args...)...).Output()
	return string(out), err
}

var (
	nixPinRef = regexp.MustCompile(`^github:([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/([0-9a-f]{40})$`)
	hex40     = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ParseNixpkgsPin splits github:owner/repo/<rev> into its parts.
func ParseNixpkgsPin(pin string) (owner, repo, rev string, err error) {
	m := nixPinRef.FindStringSubmatch(pin)
	if m == nil {
		return "", "", "", fmt.Errorf("nixpkgs pin %q is not github:owner/repo/<40-hex rev>", pin)
	}
	return m[1], m[2], m[3], nil
}

// LatestNixpkgsRev resolves the head commit of branch for the repo named by pin.
func LatestNixpkgsRev(pin, branch string) (string, error) {
	owner, repo, _, err := ParseNixpkgsPin(pin)
	if err != nil {
		return "", err
	}
	ref := "refs/heads/" + branch
	out, err := NixLsRemote("https://github.com/"+owner+"/"+repo, ref)
	if err != nil {
		return "", fmt.Errorf("resolving %s of %s/%s: %w", branch, owner, repo, err)
	}
	f := strings.Fields(out)
	if len(f) != 2 || f[1] != ref || !hex40.MatchString(f[0]) {
		return "", fmt.Errorf("unexpected git ls-remote output for %s of %s/%s: %q", branch, owner, repo, out)
	}
	return f[0], nil
}
