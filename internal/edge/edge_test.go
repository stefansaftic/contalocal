package edge

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/store"
)

type fakeResolver struct {
	target string
	id     int64
	port   int
}

func (f *fakeResolver) HTTPTarget(_ context.Context, id int64, port int) (string, error) {
	f.id, f.port = id, port
	return f.target, nil
}

func TestEdgeRoutesByHost(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "host="+r.Host)
	}))
	defer upstream.Close()

	st := store.NewMemory()
	for _, d := range []store.Doc{
		{"instanceId": int64(100000001), "name": "vmd1"},
		{"instanceId": int64(100000002), "name": "vmd2"},
	} {
		if err := st.Put("instances", str(d["name"]), d); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{EdgeAddr: "127.0.0.1:0", EdgeHost: "server.localhost", EdgePort: 80, InstanceDomain: "example.test"}
	r := &fakeResolver{target: upstream.URL}
	s := New(cfg, st, r)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	}()

	for _, host := range []string{"vmd1.server.localhost", "vmd1.example.test", "vmd1.contalocal.internal"} {
		req, _ := http.NewRequest("GET", "http://"+s.Addr()+"/", nil)
		req.Host = host
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), "host="+host) {
			t.Fatalf("%s: %d %q", host, resp.StatusCode, body)
		}
		if r.id != 100000001 || r.port != 80 {
			t.Fatalf("%s resolved %d:%d", host, r.id, r.port)
		}
	}

	req, _ := http.NewRequest("GET", "http://"+s.Addr()+"/", nil)
	req.Host = "nope.server.localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown host: %d", resp.StatusCode)
	}
}
