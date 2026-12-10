package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"testing"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/registry"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

// TestCoverageMatchesReadme keeps the operation count in the README honest.
// Anyone adding a service or a route sees this fail with the number to write
// down, instead of shipping stale documentation again.
func TestCoverageMatchesReadme(t *testing.T) {
	h, err := server.New(config.Config{}, store.NewMemory(), registry.Services(runtime.Noop{}))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	resp, err := http.Get(ts.URL + "/_contalocal/coverage")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var cov struct {
		Implemented []server.Op `json:"implemented"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cov); err != nil {
		t.Fatal(err)
	}

	readme, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	// Both statements must agree with the live coverage list. Other counts in
	// the README (e.g. "78 operations that cntb calls") describe something else.
	for _, re := range []*regexp.Regexp{
		regexp.MustCompile(`Status: early but usable\. (\d+) operations`),
		regexp.MustCompile(`Live list: [^\n]*\((\d+) operations\)`),
	} {
		m := re.FindStringSubmatch(string(readme))
		if m == nil {
			t.Fatalf("README does not match %q", re.String())
		}
		got, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("operation count %q: %v", m[1], err)
		}
		if got != len(cov.Implemented) {
			t.Fatalf("README says %d operations, coverage reports %d: update the README", got, len(cov.Implemented))
		}
	}

	// Two services registering the same shape would silently under- or
	// over-report the surface.
	seen := map[string]bool{}
	for _, op := range cov.Implemented {
		k := op.Method + " " + op.Pattern
		if seen[k] {
			t.Fatalf("duplicate coverage entry %s", k)
		}
		seen[k] = true
	}
}

// TestCoverageCoversBundledSpec pins the route shapes of the OpenAPI spec
// bundled with cntb 1.7. Adding a route to the fixture is how a spec update is
// acknowledged; removing an implemented route fails here even if the README
// count happens to stay the same.
func TestCoverageCoversBundledSpec(t *testing.T) {
	raw, err := os.ReadFile("spec_routes.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Source   string     `json:"source"`
		Captured string     `json:"captured"`
		Routes   [][]string `json:"routes"`
	}
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	if len(spec.Routes) == 0 || spec.Source == "" || spec.Captured == "" {
		t.Fatalf("spec fixture is incomplete: %d routes", len(spec.Routes))
	}
	have := map[string]bool{}
	for _, op := range coverageOps(t) {
		have[op.Method+" "+shape(op.Pattern)] = true
	}
	var missing []string
	for _, route := range spec.Routes {
		if len(route) != 2 {
			t.Fatalf("bad fixture entry: %v", route)
		}
		if !have[route[0]+" "+route[1]] {
			missing = append(missing, route[0]+" "+route[1])
		}
	}
	if len(missing) > 0 {
		t.Fatalf("%d spec route(s) have no implementation: %v", len(missing), missing)
	}
}

var paramRe = regexp.MustCompile(`\{[^}]+\}`)

func shape(pattern string) string { return paramRe.ReplaceAllString(pattern, "{}") }

func coverageOps(t *testing.T) []server.Op {
	t.Helper()
	h, err := server.New(config.Config{}, store.NewMemory(), registry.Services(runtime.Noop{}))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	resp, err := http.Get(ts.URL + "/_contalocal/coverage")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var cov struct {
		Implemented []server.Op `json:"implemented"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&cov); err != nil {
		t.Fatal(err)
	}
	return cov.Implemented
}
