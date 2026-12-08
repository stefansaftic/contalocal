// Package edge implements a LocalStack-style HTTP edge proxy: one port,
// Host-based routing, and zero DNS setup for *.localhost names.
package edge

import (
	"context"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"

	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/services/dns"
	"github.com/stefansaftic/contalocal/internal/store"
)

// Resolver maps an instance and container port to an HTTP base URL reachable
// from the emulator process.
type Resolver interface {
	HTTPTarget(ctx context.Context, instanceID int64, port int) (string, error)
}

type Server struct {
	cfg    config.Config
	st     store.Store
	r      Resolver
	srv    *http.Server
	actual string
}

func New(cfg config.Config, st store.Store, r Resolver) *Server {
	return &Server{cfg: cfg, st: st, r: r}
}

func (s *Server) Start() error {
	if strings.TrimSpace(s.cfg.EdgeAddr) == "" {
		return nil
	}
	ln, err := net.Listen("tcp", s.cfg.EdgeAddr)
	if err != nil {
		return err
	}
	s.actual = ln.Addr().String()
	s.srv = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("edge proxy: %v", err)
		}
	}()
	return nil
}

func (s *Server) Addr() string { return s.actual }

func (s *Server) Shutdown(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	return s.srv.Shutdown(ctx)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	host := strings.ToLower(r.Host)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")

	label := s.instanceLabel(host)
	if label == "" {
		http.NotFound(w, r)
		return
	}
	id := s.instanceID(label)
	if id == 0 {
		http.Error(w, "no such instance: "+label, http.StatusNotFound)
		return
	}
	target, err := s.r.HTTPTarget(r.Context(), id, s.cfg.EdgePort)
	if err != nil {
		http.Error(w, "instance has no reachable workload: "+err.Error(), http.StatusBadGateway)
		return
	}
	u, err := url.Parse(target)
	if err != nil {
		http.Error(w, "invalid upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	if r.Header.Get("X-Forwarded-Proto") == "" {
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		r.Header.Set("X-Forwarded-Proto", scheme)
	}
	r.Header.Set("X-Forwarded-Host", r.Host)
	proxy := httputil.NewSingleHostReverseProxy(u)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		log.Printf("edge proxy: %s -> %s: %v", r.Host, target, err)
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
	}
	proxy.ServeHTTP(w, r)
}

func (s *Server) instanceLabel(host string) string {
	suffixes := []string{s.cfg.EdgeHost, "localhost", dns.InstanceDomain(s.cfg), "contalocal.internal"}
	for _, suffix := range suffixes {
		suffix = strings.Trim(strings.ToLower(suffix), ".")
		if suffix == "" {
			continue
		}
		if host == suffix {
			return ""
		}
		if strings.HasSuffix(host, "."+suffix) {
			label := strings.TrimSuffix(host, "."+suffix)
			if label != "" && !strings.Contains(label, ".") {
				return label
			}
		}
	}
	return ""
}

func (s *Server) instanceID(name string) int64 {
	docs, err := s.st.List("instances")
	if err != nil {
		return 0
	}
	for _, d := range docs {
		if !strings.EqualFold(str(d["name"]), name) {
			continue
		}
		if f, ok := d["instanceId"].(float64); ok {
			return int64(f)
		}
		if n, ok := d["instanceId"].(int64); ok {
			return n
		}
	}
	return 0
}

func str(v any) string {
	s, _ := v.(string)
	return s
}
