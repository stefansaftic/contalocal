// Package config loads runtime configuration from environment variables.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config holds all runtime settings. Every field has a zero-config default.
type Config struct {
	Addr         string   // listen address
	Store        string   // "memory" or "sqlite"
	DataDir      string   // directory for the sqlite file
	Services     []string // enabled services; empty means all
	TenantID     string
	CustomerID   string
	ClientID     string
	ClientSecret string
	APIUser      string
	APIPassword  string
	StrictAuth   bool // when false, any credentials are accepted
	// Latency is the delay between instance state transitions (0 = instant,
	// transitions complete synchronously, which suits tests).
	Latency time.Duration
	// Runtime selects how instances are backed: "auto" (docker if an engine is
	// reachable, else noop), "docker" (fail if unreachable) or "noop".
	Runtime string
	// GuestRuntime selects the Docker guest: "container" (lightweight, current
	// default) or "systemd" (privileged systemd cloud guest, like Floci's
	// systemd AMIs). Systemd guests need an apt-based image.
	GuestRuntime string
	// FirewallMode selects where Contabo-compatible firewalls are enforced:
	// "host" (default, network-level nftables helper outside the guest),
	// "guest" (OS-level iptables inside the guest), or "auto" (host when the
	// helper is available, guest fallback).
	FirewallMode string
	// PrivatePool is the address space handed to private networks. The default
	// mirrors Contabo's 10.0.0.0/8 range; set it to 198.19.0.0/16 (the RFC 2544
	// range) to avoid collisions with local Docker, Tailscale or VPN networks.
	PrivatePool string
	// PrivateLifecycle selects whether joining a network simulates Contabo's
	// reinstall/restart requirement ("contabo", default) or attaches the NIC
	// immediately ("live", convenient for one-shot labs).
	PrivateLifecycle string
	// StrictAddOns requires the privateNetworking add-on before an instance can
	// join a private network, like the live API (default true).
	StrictAddOns bool
	BindAddr     string // host interface for instance SSH port mappings
	// MacvlanParent is the engine interface used as the parent of private
	// networks. macvlan keeps them isolated from every other bridge; when the
	// engine does not support it the driver falls back to an internal bridge.
	MacvlanParent string
	ImageQuotaMb  int // custom-image quota shown by GET /v1/compute/images/stats
	// PublishPorts are container TCP ports exposed on the host for every
	// instance, e.g. 80 and 443 for HTTP workloads. Host 0 means random.
	PublishPorts []PortMapping
	// InstanceDomain is the suffix used for instance names in PTR records and
	// cloud-init (vmd<id>.<domain>). The default mirrors the real provider.
	InstanceDomain string
	// DNSAddr is the UDP/TCP address for the emulated contalocal.internal DNS
	// server. Empty disables it. A high port is the default because binding 53
	// needs privileges on most systems.
	DNSAddr string
	// EdgeAddr is the HTTP edge proxy address. Requests are routed by Host,
	// e.g. vmd1.server.localhost, to the instance's port EdgePort.
	EdgeAddr string
	// EdgeHost is the hostname suffix used by the edge proxy.
	EdgeHost string
	// EdgePort is the container port the edge proxy forwards to.
	EdgePort int
	// S3URL is the S3 endpoint returned by the object-storage API and used by
	// host tools, e.g. http://127.0.0.1:7480.
	S3URL string
	// S3InternalURL is the S3 endpoint injected into guests, e.g.
	// http://host.docker.internal:7480.
	S3InternalURL string
	// S3AccessKey and S3SecretKey are the local gateway credentials.
	S3AccessKey string
	S3SecretKey string
	// S3TenantID is the S3 tenant id shown by the object-storage API. It is
	// derived from the customer id when empty.
	S3TenantID string
	// S3CACert is a PEM file trusted by guests for the local HTTPS S3 gateway.
	// Empty disables CA injection.
	S3CACert string
	// ResourceLimits applies the emulated plan's CPU and RAM as Docker limits.
	// Disable it for labs that run several large guests on a smaller engine.
	ResourceLimits bool
}

// Load reads configuration from CONTA_LOCAL_* environment variables.
func Load() Config {
	c := Config{
		Addr:             env("CONTA_LOCAL_ADDR", ":4580"),
		Store:            env("CONTA_LOCAL_STORE", "memory"),
		DataDir:          env("CONTA_LOCAL_DATA_DIR", "./data"),
		TenantID:         env("CONTA_LOCAL_TENANT_ID", "DE"),
		CustomerID:       env("CONTA_LOCAL_CUSTOMER_ID", "12345678"),
		ClientID:         env("CONTA_LOCAL_CLIENT_ID", "INT-12345678"),
		ClientSecret:     env("CONTA_LOCAL_CLIENT_SECRET", "local-client-secret"),
		APIUser:          env("CONTA_LOCAL_API_USER", "local@example.com"),
		APIPassword:      env("CONTA_LOCAL_API_PASSWORD", "local-api-password"),
		StrictAuth:       envBool("CONTA_LOCAL_STRICT_AUTH", false),
		Runtime:          env("CONTA_LOCAL_RUNTIME", "auto"),
		GuestRuntime:     env("CONTA_LOCAL_GUEST_RUNTIME", "container"),
		FirewallMode:     env("CONTA_LOCAL_FIREWALL_MODE", "host"),
		PrivatePool:      env("CONTA_LOCAL_PRIVATE_POOL", "10.0.0.0/8"),
		PrivateLifecycle: env("CONTA_LOCAL_PRIVATE_LIFECYCLE", "contabo"),
		StrictAddOns:     envBool("CONTA_LOCAL_STRICT_ADDONS", true),
		BindAddr:         env("CONTA_LOCAL_BIND_ADDR", "127.0.0.1"),
		MacvlanParent:    env("CONTA_LOCAL_MACVLAN_PARENT", "eth0"),
		ImageQuotaMb:     envInt("CONTA_LOCAL_IMAGE_QUOTA_MB", 25600),
		PublishPorts:     envPortMappings("CONTA_LOCAL_PUBLISH_PORTS"),
		InstanceDomain:   env("CONTA_LOCAL_INSTANCE_DOMAIN", "contalocal.internal"),
		DNSAddr:          envRaw("CONTA_LOCAL_DNS_ADDR", "127.0.0.1:15353"),
		EdgeAddr:         envRaw("CONTA_LOCAL_EDGE_ADDR", "127.0.0.1:8080"),
		EdgeHost:         env("CONTA_LOCAL_EDGE_HOST", "server.localhost"),
		EdgePort:         envInt("CONTA_LOCAL_EDGE_PORT", 80),
		S3URL:            envRaw("CONTA_LOCAL_S3_URL", "https://127.0.0.1:7481"),
		S3InternalURL:    envRaw("CONTA_LOCAL_S3_INTERNAL_URL", "https://host.docker.internal:7481"),
		S3AccessKey:      env("CONTA_LOCAL_S3_ACCESS_KEY", "test"),
		S3SecretKey:      env("CONTA_LOCAL_S3_SECRET_KEY", "test"),
		S3TenantID:       env("CONTA_LOCAL_S3_TENANT_ID", ""),
		S3CACert:         envRaw("CONTA_LOCAL_S3_CA", "certs/ca.crt"),
		ResourceLimits:   envBool("CONTA_LOCAL_RESOURCE_LIMITS", true),
	}
	c.Latency = time.Second
	if v := os.Getenv("CONTA_LOCAL_LATENCY"); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d >= 0 {
			c.Latency = d
		} else if n, err := strconv.Atoi(v); err == nil && n >= 0 { // bare number = milliseconds
			c.Latency = time.Duration(n) * time.Millisecond
		}
	}
	if s := strings.TrimSpace(os.Getenv("CONTA_LOCAL_SERVICES")); s != "" {
		for _, p := range strings.Split(s, ",") {
			if p = strings.TrimSpace(p); p != "" {
				c.Services = append(c.Services, p)
			}
		}
	}
	return c
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// envRaw also honours an explicitly empty value, which is how the DNS server
// is disabled.
func envRaw(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}

func envBool(k string, def bool) bool {
	if v := os.Getenv(k); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			return b
		}
	}
	return def
}

func envInt(k string, def int) int {
	if v := os.Getenv(k); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

// PortMapping mirrors runtime.PortMapping without making config depend on the
// runtime package.
type PortMapping struct {
	Container int
	Host      int
}

// envPortMappings parses "80,443" (random host ports) or "80:8080,443:8443"
// (fixed host ports), ignoring invalid entries.
func envPortMappings(k string) []PortMapping {
	raw := strings.TrimSpace(os.Getenv(k))
	if raw == "" {
		return nil
	}
	var out []PortMapping
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, ":", 2)
		container, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil || container <= 0 || container > 65535 {
			continue
		}
		host := 0
		if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			host, err = strconv.Atoi(strings.TrimSpace(parts[1]))
			if err != nil || host <= 0 || host > 65535 {
				continue
			}
		}
		out = append(out, PortMapping{Container: container, Host: host})
	}
	return out
}
