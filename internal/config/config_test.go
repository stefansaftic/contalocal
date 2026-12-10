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
