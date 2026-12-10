package docker

import (
	"strings"
	"testing"

	"github.com/stefansaftic/contalocal/internal/runtime"
)

func TestFirewallScriptRendersRules(t *testing.T) {
	script := firewallScript([]runtime.FirewallRule{{
		Protocol: "tcp", DestPorts: []string{"80", "1000-2000"},
		SrcIPv4: []string{"10.0.0.0/8", "AnyIPv4"},
		SrcIPv6: []string{"2001:db8::/32"},
		Action:  "accept",
	}})
	for _, want := range []string{
		"iptables -A CONTA_LOCAL_FW -s 10.0.0.0/8 -p tcp -m multiport --dports 80,1000:2000 -j ACCEPT",
		"iptables -A CONTA_LOCAL_FW -p tcp -m multiport --dports 80,1000:2000 -j ACCEPT",
		"ip6tables -A CONTA_LOCAL_FW -s 2001:db8::/32 -p tcp -m multiport --dports 80,1000:2000 -j ACCEPT",
		"iptables -A CONTA_LOCAL_FW -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT",
		"iptables -A CONTA_LOCAL_FW -i lo -j ACCEPT",
		"ip6tables -A CONTA_LOCAL_FW -i lo -j ACCEPT",
		"ip6tables -A CONTA_LOCAL_FW -p ipv6-icmp --icmpv6-type 135 -j ACCEPT",
		"iptables -I INPUT 1 -j CONTA_LOCAL_FW",
		"ip6tables -I INPUT 1 -j CONTA_LOCAL_FW",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script misses %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "ip6tables -A CONTA_LOCAL_FW -s 10.0.0.0/8") {
		t.Error("IPv4 source leaked into ip6tables")
	}
	if strings.Contains(script, "iptables -A CONTA_LOCAL_FW -s 2001:db8::/32") {
		t.Error("IPv6 source leaked into iptables")
	}
}

func TestFirewallScriptEmptyRemovesChain(t *testing.T) {
	script := firewallScript(nil)
	if !strings.Contains(script, "-X CONTA_LOCAL_FW") || !strings.Contains(script, "-D INPUT -j CONTA_LOCAL_FW") {
		t.Fatalf("no cleanup:\n%s", script)
	}
	if strings.Contains(script, "-N CONTA_LOCAL_FW") {
		t.Fatalf("empty firewall must not create a chain:\n%s", script)
	}
}

func TestFirewallScriptDefaultBlockCoversBothFamilies(t *testing.T) {
	// The API's terminal block-all rule has empty source lists.
	script := firewallScript([]runtime.FirewallRule{{Action: "drop"}})
	if !strings.Contains(script, "iptables -A CONTA_LOCAL_FW -j DROP") ||
		!strings.Contains(script, "ip6tables -A CONTA_LOCAL_FW -j DROP") {
		t.Fatalf("default block not applied to both families:\n%s", script)
	}
}

func TestFirewallScriptProtocols(t *testing.T) {
	icmp := firewallScript([]runtime.FirewallRule{{Protocol: "icmp", SrcIPv4: []string{"AnyIPv4"}, SrcIPv6: []string{"AnyIPv6"}, Action: "accept"}})
	if !strings.Contains(icmp, "iptables -A CONTA_LOCAL_FW -p icmp -j ACCEPT") ||
		!strings.Contains(icmp, "ip6tables -A CONTA_LOCAL_FW -p ipv6-icmp -j ACCEPT") {
		t.Fatalf("icmp:\n%s", icmp)
	}
	// Ports without a protocol match both TCP and UDP.
	any := firewallScript([]runtime.FirewallRule{{DestPorts: []string{"53"}, SrcIPv4: []string{"AnyIPv4"}, Action: "accept"}})
	if !strings.Contains(any, "-p tcp -m multiport --dports 53") ||
		!strings.Contains(any, "-p udp -m multiport --dports 53") {
		t.Fatalf("any-protocol ports:\n%s", any)
	}
}

func TestFirewallScriptAnyProtocolWithPorts(t *testing.T) {
	script := firewallScript([]runtime.FirewallRule{{
		Protocol: "any", DestPorts: []string{"53"},
		SrcIPv4: []string{"AnyIPv4"}, Action: "accept",
	}})
	for _, want := range []string{
		"iptables -A CONTA_LOCAL_FW -p tcp -m multiport --dports 53 -j ACCEPT",
		"iptables -A CONTA_LOCAL_FW -p udp -m multiport --dports 53 -j ACCEPT",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("missing %q:\n%s", want, script)
		}
	}
	if strings.Contains(script, "-p any") {
		t.Errorf("literal any leaked into iptables:\n%s", script)
	}
}
