package buildplan

import (
	"testing"

	"github.com/tuna-os/remora/internal/bootc"
)

func TestLayered(t *testing.T) {
	const tag = "localhost/remora:latest"
	local := &bootc.Deployment{Image: tag + "@sha256:abc", Transport: "containers-storage"}
	upstream := &bootc.Deployment{Image: "quay.io/fedora/fedora-bootc:latest", Transport: "registry"}
	cases := []struct {
		name   string
		status bootc.Status
		want   bool
	}{
		{"booted layered", bootc.Status{Booted: local}, true},
		{"booted upstream", bootc.Status{Booted: upstream}, false},
		{"layered and staged", bootc.Status{Booted: upstream, Staged: local}, true},
		{"switched away, not rebooted", bootc.Status{Booted: local, Staged: upstream}, false},
		{"no deployment", bootc.Status{}, false},
	}
	for _, c := range cases {
		if got := Layered(c.status, tag); got != c.want {
			t.Errorf("%s: Layered = %v, want %v", c.name, got, c.want)
		}
	}
}
