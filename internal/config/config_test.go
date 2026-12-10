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
	if got := Load().PrivatePool; got != "10.0.0.0/8" {
		t.Fatalf("private pool = %q, want default 10.0.0.0/8", got)
	}
	t.Setenv("CONTA_LOCAL_PRIVATE_POOL", "198.19.0.0/16")
	if got := Load().PrivatePool; got != "198.19.0.0/16" {
		t.Fatalf("private pool = %q, want 198.19.0.0/16", got)
	}
}

func TestPrivateLifecycleAndAddOnDefaults(t *testing.T) {
	t.Setenv("CONTA_LOCAL_PRIVATE_LIFECYCLE", "")
	t.Setenv("CONTA_LOCAL_STRICT_ADDONS", "")
	c := Load()
	if c.PrivateLifecycle != "contabo" {
		t.Fatalf("private lifecycle = %q, want contabo", c.PrivateLifecycle)
	}
	if !c.StrictAddOns {
		t.Fatal("strict add-ons should default to true")
	}
	t.Setenv("CONTA_LOCAL_PRIVATE_LIFECYCLE", "live")
	t.Setenv("CONTA_LOCAL_STRICT_ADDONS", "false")
	c = Load()
	if c.PrivateLifecycle != "live" || c.StrictAddOns {
		t.Fatalf("override = %q/%v, want live/false", c.PrivateLifecycle, c.StrictAddOns)
	}
}
