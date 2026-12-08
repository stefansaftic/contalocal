package docker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type candidate struct {
	host     string
	explicit bool // set by the user: failure is an error, not a fall-through
	source   string
}

// candidates lists engine endpoints in priority order. ctxHost is the endpoint
// of the active `docker context` ("" if unknown).
func candidates(getenv func(string) string, home, ctxHost string) []candidate {
	var out []candidate
	add := func(host, src string, explicit bool) {
		if host != "" {
			out = append(out, candidate{normalize(host), explicit, src})
		}
	}
	add(getenv("CONTA_LOCAL_DOCKER_HOST"), "CONTA_LOCAL_DOCKER_HOST", true)
	add(getenv("DOCKER_HOST"), "DOCKER_HOST", true)
	add(ctxHost, "docker context", false)
	if home != "" {
		globs, _ := filepath.Glob(filepath.Join(home, ".colima", "*", "docker.sock"))
		for _, g := range globs {
			add("unix://"+g, "colima", false)
		}
		for _, p := range []string{
			".rancher-desktop/docker.sock", ".orbstack/run/docker.sock",
			".local/share/containers/podman/machine/podman.sock",
		} {
			if _, err := os.Stat(filepath.Join(home, p)); err == nil {
				add("unix://"+filepath.Join(home, p), p, false)
			}
		}
	}
	if x := getenv("XDG_RUNTIME_DIR"); x != "" {
		add("unix://"+filepath.Join(x, "podman", "podman.sock"), "podman", false)
	}
	add("unix:///var/run/docker.sock", "default socket", false)
	return out
}

func normalize(h string) string {
	if strings.HasPrefix(h, "/") {
		return "unix://" + h
	}
	return h
}

// Discover returns a client for the first engine that answers.
// An explicitly configured endpoint that does not answer is an error.
func Discover(ctx context.Context) (*Client, error) {
	home, _ := os.UserHomeDir()
	var tried []string
	for _, cand := range candidates(os.Getenv, home, contextHost(ctx)) {
		c, err := NewClient(cand.host)
		if err == nil {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err = c.Ping(pctx)
			cancel()
		}
		if err == nil {
			return c, nil
		}
		if cand.explicit {
			return nil, fmt.Errorf("container engine at %s (%s) is not reachable: %v", cand.host, cand.source, err)
		}
		tried = append(tried, cand.host)
	}
	return nil, fmt.Errorf("no container engine reachable (tried: %s); start Colima/Podman/Docker or set CONTA_LOCAL_DOCKER_HOST", strings.Join(tried, ", "))
}

// contextHost asks the docker CLI (if installed) for the active context endpoint.
func contextHost(ctx context.Context) string {
	bin, err := exec.LookPath("docker")
	if err != nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, bin, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
