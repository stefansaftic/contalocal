package admin_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stefansaftic/contalocal/internal/admin"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/store"
)

func TestConsoleAssets(t *testing.T) {
	h, err := server.New(config.Config{TenantID: "DE", CustomerID: "1"}, store.NewMemory(), []server.Service{admin.New(), tags.New()})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	// The console is served without a token; the API calls it makes are not.
	res, err := http.Get(ts.URL + "/_admin/")
	if err != nil {
		t.Fatal(err)
	}
	body := readAll(t, res)
	if res.StatusCode != 200 || !strings.Contains(body, "ContaLocal Console") {
		t.Fatalf("index: %d %q", res.StatusCode, body)
	}
	if ct := res.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("index content type: %q", ct)
	}
	if csp := res.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("missing CSP: %q", csp)
	}

	for path, want := range map[string]string{
		"/_admin/app.js":      "function render",
		"/_admin/style.css":   "--accent",
		"/_admin/favicon.svg": "<svg",
	} {
		res, err := http.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, res); res.StatusCode != 200 || !strings.Contains(got, want) {
			t.Fatalf("%s: %d", path, res.StatusCode)
		}
	}

	// Unknown paths fall back to the SPA shell.
	res, err = http.Get(ts.URL + "/_admin/instances/100000001")
	if err != nil {
		t.Fatal(err)
	}
	if got := readAll(t, res); res.StatusCode != 200 || !strings.Contains(got, "app.js") {
		t.Fatalf("fallback: %d", res.StatusCode)
	}

	// /_admin redirects to the canonical directory URL.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	// The root is the human entry point and redirects to the console.
	res, err = client.Get(ts.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/_admin/" {
		t.Fatalf("root redirect: %d %q", res.StatusCode, res.Header.Get("Location"))
	}
	res.Body.Close()

	res, err = client.Get(ts.URL + "/_admin")
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/_admin/" {
		t.Fatalf("redirect: %d %q", res.StatusCode, res.Header.Get("Location"))
	}

	// The API itself still requires a token.
	res, err = client.Get(ts.URL + "/v1/tags")
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("API should stay authenticated: %d", res.StatusCode)
	}
}

func readAll(t *testing.T, res *http.Response) string {
	t.Helper()
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
