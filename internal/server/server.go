// Package server wires the HTTP gateway, auth and the enabled services together.
package server

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/stefansaftic/contalocal/internal/auth"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/rbac"
	"github.com/stefansaftic/contalocal/internal/store"
)

// Deps are shared by all services.
type Deps struct {
	Cfg   config.Config
	Store store.Store
	Now   func() time.Time
	Auth  *auth.Auth
}

// Service is one independently enabled API area (e.g. "tags").
type Service interface {
	Name() string
	Register(r *Router, d Deps)
}

// Op describes one implemented operation, for the coverage endpoint.
type Op struct {
	Service string `json:"service"`
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
}

// Resetter is optionally implemented by services that hold state outside the
// store (e.g. containers) and must clean it up on POST /_contalocal/reset.
type Resetter interface{ Reset() error }

// Starter is optionally implemented by services that need to reconcile
// external state once all services are registered (e.g. reapply firewalls).
type Starter interface {
	Start(ctx context.Context) error
}

// Middleware is optionally implemented by services that observe every request
// (e.g. audit logging). It wraps the whole mux, outside authentication.
type Middleware interface {
	Wrap(next http.Handler) http.Handler
}

// Router registers authenticated routes and records them for coverage.
type Router struct {
	mux     *http.ServeMux
	auth    *auth.Auth
	authz   Authorizer
	service string
	ops     *[]Op
}

// Authorizer decides whether a token subject may call an operation. It is nil
// unless role enforcement is enabled (CONTA_LOCAL_STRICT_AUTH=true).
type Authorizer interface {
	Allow(subject string, r *http.Request, method, pattern string) bool
}

// Handle registers an authenticated route, e.g. Handle("GET", "/v1/tags/{tagId}", h).
func (r *Router) Handle(method, pattern string, h http.HandlerFunc) {
	*r.ops = append(*r.ops, Op{Service: r.service, Method: method, Pattern: pattern})
	r.mux.HandleFunc(method+" "+pattern, r.auth.Require(r.authorize(method, pattern, h)))
}

func (r *Router) authorize(method, pattern string, h http.HandlerFunc) http.HandlerFunc {
	return r.authorizeFunc(method, func(*http.Request) string { return pattern }, h)
}

func (r *Router) authorizeFunc(method string, pattern func(*http.Request) string, h http.HandlerFunc) http.HandlerFunc {
	if r.authz == nil {
		return h
	}
	return func(w http.ResponseWriter, req *http.Request) {
		subject, _ := r.auth.Subject(req)
		if !r.authz.Allow(subject, req, method, pattern(req)) {
			httpx.Error(w, http.StatusForbidden, "Forbidden resource")
			return
		}
		h(w, req)
	}
}

// HandleRaw registers an authenticated route without adding it to coverage.
// It exists for dispatchers that serve more than one real operation;
// authPattern maps a request to the permission of the operation it will run.
func (r *Router) HandleRaw(method, pattern string, h http.HandlerFunc, authPattern func(*http.Request) string) {
	r.mux.HandleFunc(method+" "+pattern, r.auth.Require(r.authorizeFunc(method, authPattern, h)))
}

// Record adds a coverage entry without registering a mux pattern.
func (r *Router) Record(method, pattern string) {
	*r.ops = append(*r.ops, Op{Service: r.service, Method: method, Pattern: pattern})
}

// HandleOpen registers an unauthenticated admin route (not part of the emulated API).
func (r *Router) HandleOpen(method, pattern string, h http.HandlerFunc) {
	r.mux.HandleFunc(method+" "+pattern, h)
}

// New builds the HTTP handler with the named services enabled (all if enabled is empty).
func New(cfg config.Config, st store.Store, all []Service) (http.Handler, error) {
	for _, n := range cfg.Services {
		if !slices.ContainsFunc(all, func(s Service) bool { return s.Name() == n }) {
			return nil, fmt.Errorf("unknown service %q in CONTA_LOCAL_SERVICES", n)
		}
	}
	mux := http.NewServeMux()
	a := auth.New(cfg)
	a.Restore(st)
	d := Deps{Cfg: cfg, Store: st, Now: time.Now, Auth: a}
	var authz Authorizer
	if cfg.StrictAuth {
		authz = rbac.New(st, cfg.APIUser)
	}
	var ops []Op
	var enabled []string
	var resetters []Resetter
	var starters []Starter
	var wrappers []Middleware
	for _, s := range all {
		if len(cfg.Services) > 0 && !slices.Contains(cfg.Services, s.Name()) {
			continue
		}
		s.Register(&Router{mux: mux, auth: a, authz: authz, service: s.Name(), ops: &ops}, d)
		enabled = append(enabled, s.Name())
		if rs, ok := s.(Resetter); ok {
			resetters = append(resetters, rs)
		}
		if st, ok := s.(Starter); ok {
			starters = append(starters, st)
		}
		if mw, ok := s.(Middleware); ok {
			wrappers = append(wrappers, mw)
		}
	}
	for _, st := range starters {
		if err := st.Start(context.Background()); err != nil {
			log.Printf("server: starting service: %v", err)
		}
	}

	mux.HandleFunc(auth.TokenPath, a.TokenHandler)
	mux.HandleFunc("GET /_contalocal/health", func(w http.ResponseWriter, _ *http.Request) {
		httpx.JSON(w, 200, map[string]any{"status": "ok", "runtime": cfg.Runtime, "services": enabled})
	})
	mux.HandleFunc("GET /_contalocal/coverage", func(w http.ResponseWriter, _ *http.Request) {
		sort.SliceStable(ops, func(i, j int) bool { return ops[i].Pattern < ops[j].Pattern })
		httpx.JSON(w, 200, map[string]any{"implemented": ops})
	})
	mux.HandleFunc("POST /_contalocal/reset", func(w http.ResponseWriter, _ *http.Request) {
		for _, rs := range resetters { // before the store is wiped, so they can still read it
			if err := rs.Reset(); err != nil {
				httpx.Error(w, 500, err.Error())
				return
			}
		}
		if err := st.Reset(); err != nil {
			httpx.Error(w, 500, err.Error())
			return
		}
		httpx.NoContent(w)
	})
	// Anything under /v1/ that no enabled service handles: say so clearly.
	mux.HandleFunc("/v1/", func(w http.ResponseWriter, r *http.Request) {
		httpx.Error(w, http.StatusNotImplemented,
			fmt.Sprintf("%s %s is not implemented by contalocal (see /_contalocal/coverage)", r.Method, r.URL.Path))
	})
	var h http.Handler = mux
	for _, mw := range wrappers {
		h = mw.Wrap(h)
	}
	return logging(h), nil
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (s *statusWriter) WriteHeader(c int) { s.status = c; s.ResponseWriter.WriteHeader(c) }

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(sw, r)
		log.Printf("%s %s -> %d", r.Method, r.URL.Path, sw.status)
	})
}
