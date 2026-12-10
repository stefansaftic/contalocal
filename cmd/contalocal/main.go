// Command contalocal is an unofficial local emulator of a VPS provider API.
package main

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/stefansaftic/contalocal/internal/admin"
	"github.com/stefansaftic/contalocal/internal/audit"
	"github.com/stefansaftic/contalocal/internal/config"
	"github.com/stefansaftic/contalocal/internal/edge"
	"github.com/stefansaftic/contalocal/internal/runtime"
	"github.com/stefansaftic/contalocal/internal/runtime/docker"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/services/datacenters"
	"github.com/stefansaftic/contalocal/internal/services/dns"
	"github.com/stefansaftic/contalocal/internal/services/domains"
	"github.com/stefansaftic/contalocal/internal/services/firewalls"
	"github.com/stefansaftic/contalocal/internal/services/iam"
	"github.com/stefansaftic/contalocal/internal/services/images"
	"github.com/stefansaftic/contalocal/internal/services/instances"
	"github.com/stefansaftic/contalocal/internal/services/networks"
	"github.com/stefansaftic/contalocal/internal/services/objectstorage"
	"github.com/stefansaftic/contalocal/internal/services/secrets"
	"github.com/stefansaftic/contalocal/internal/services/tags"
	"github.com/stefansaftic/contalocal/internal/services/vips"
	"github.com/stefansaftic/contalocal/internal/store"
)

func main() {
	cfg := config.Load()

	var st store.Store
	var err error
	switch cfg.Store {
	case "memory":
		st = store.NewMemory()
	case "sqlite":
		st, err = store.OpenSQLite(cfg.DataDir)
	default:
		err = errors.New("CONTA_LOCAL_STORE must be memory or sqlite")
	}
	if err != nil {
		log.Fatalf("store: %v", err)
	}
	defer st.Close()

	drv, err := chooseRuntime(cfg)
	if err != nil {
		log.Fatalf("runtime: %v", err)
	}
	log.Printf("instance runtime: %s", drv.Name())
	cfg.Runtime = drv.Name() // resolved runtime, reported by /_contalocal/health

	inst := instances.New(drv)
	h, err := server.New(cfg, st, []server.Service{
		tags.New(), secrets.New(), images.New(), inst,
		instances.NewSnapshots(inst), networks.New(drv), vips.New(), firewalls.New(drv), admin.New(),
		iam.NewUsers(), iam.NewRoles(), iam.NewAccounts(), audit.New(), datacenters.New(), dns.New(),
		objectstorage.New(), domains.New(),
	})
	if err != nil {
		log.Fatal(err)
	}

	var edgeSrv *edge.Server
	if cfg.EdgeAddr != "" {
		if resolver, ok := drv.(edge.Resolver); ok {
			edgeSrv = edge.New(cfg, st, resolver)
			if err := edgeSrv.Start(); err != nil {
				log.Printf("edge proxy disabled: %v", err)
				edgeSrv = nil
			} else if addr := edgeSrv.Addr(); addr != "" {
				log.Printf("edge proxy listening on %s (hosts like vmd1.%s)", addr, strings.TrimSuffix(cfg.EdgeHost, "."))
			}
		} else {
			log.Printf("edge proxy disabled: runtime %s has no workload resolver", drv.Name())
		}
	}

	var dnsSrv *dns.Server
	if cfg.DNSAddr != "" && (len(cfg.Services) == 0 || slices.Contains(cfg.Services, "dns")) {
		dnsSrv = dns.NewServer(cfg, st)
		if err := dnsSrv.Start(); err != nil {
			log.Printf("dns server disabled: %v", err)
			dnsSrv = nil
		} else if addr := dnsSrv.Addr(); addr != "" {
			log.Printf("dns server listening on %s (udp+tcp, zone %s)", addr, strings.TrimSuffix(dns.Zone, "."))
		}
	}

	srv := &http.Server{Addr: cfg.Addr, Handler: h, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		port := "4580"
		if _, p, err := net.SplitHostPort(cfg.Addr); err == nil && p != "" {
			port = p
		}
		log.Printf("contalocal (unofficial emulator) listening on %s, store=%s", cfg.Addr, cfg.Store)
		log.Printf("console: http://contalocal.localhost:%s/_admin/ (or http://localhost:%s/_admin/)", port, port)
		if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			log.Fatal(err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	if edgeSrv != nil {
		_ = edgeSrv.Shutdown(ctx)
	}
	if dnsSrv != nil {
		_ = dnsSrv.Shutdown(ctx)
	}
}

func chooseRuntime(cfg config.Config) (runtime.Driver, error) {
	switch cfg.Runtime {
	case "noop":
		return runtime.Noop{}, nil
	case "docker", "auto":
		c, err := docker.Discover(context.Background())
		if err != nil {
			if cfg.Runtime == "docker" {
				return nil, err
			}
			log.Printf("no container engine (%v); falling back to the metadata-only noop runtime", err)
			return runtime.Noop{}, nil
		}
		log.Printf("container engine: %s", c.Host)
		return docker.New(c, cfg.BindAddr, cfg.MacvlanParent), nil
	}
	return nil, errors.New("CONTA_LOCAL_RUNTIME must be auto, docker or noop")
}
