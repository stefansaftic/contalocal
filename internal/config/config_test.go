package config

import "testing"

func TestFirewallModeDefault(t *testing.T) {
	t.Setenv("CONTA_LOCAL_FIREWALL_MODE", "")
	if got := Load().FirewallMode; got != "host" {
		t.Fatalf("default firewall mode = %q, want host", got)
	}
}

func TestFirewallModeOverride(t *testing.T) {
	t.Setenv("CONTA_LOCAL_FIREWALL_MODE", "guest")
	if got := Load().FirewallMode; got != "guest" {
		t.Fatalf("firewall mode = %q, want guest", got)
	}
}

func TestPrivatePoolDefaultAndOverride(t *testing.T) {
	t.Setenv("CONTA_LOCAL_PRIVATE_POOL", "")
	if got := Load().PrivatePool; got != "198.19.0.0/16" {
		t.Fatalf("private pool = %q, want default", got)
	}
	t.Setenv("CONTA_LOCAL_PRIVATE_POOL", "10.0.0.0/8")
	if got := Load().PrivatePool; got != "10.0.0.0/8" {
		t.Fatalf("private pool = %q, want 10.0.0.0/8", got)
	}
}
