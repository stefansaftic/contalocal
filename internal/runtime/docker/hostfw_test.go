package docker

import (
	"strings"
	"testing"

	"github.com/stefansaftic/contalocal/internal/runtime"
)

func TestNFTRulesetBasicAllowAndTerminalDrop(t *testing.T) {
	rules := []runtime.FirewallRule{
		{Protocol: "tcp", DestPorts: []string{"22"}, SrcIPv4: []string{"AnyIPv4"}, SrcIPv6: []string{"AnyIPv6"}, Action: "accept"},
		{Protocol: "", Action: "drop"}, // API terminal block-all rule
	}
	spec := nftRuleset("cl_fw_1", "198.18.0.2", "2001:db8::2", rules)
	for _, want := range []string{
		"table inet cl_fw_1 {",
		"chain output {",
		"chain forward {",
		"ip daddr 198.18.0.2 ct state established,related accept",
		"ip daddr 198.18.0.2 tcp dport 22 accept",
		"ip daddr 198.18.0.2 drop",
		"ip6 daddr 2001:db8::2 tcp dport 22 accept",
		"ip6 daddr 2001:db8::2 drop",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("missing %q in:\n%s", want, spec)
		}
	}
}

func TestNFTRulesetSourceAndPortSets(t *testing.T) {
	rules := []runtime.FirewallRule{
		{
			Protocol:  "",
			DestPorts: []string{"53", "8000-8100"},
			SrcIPv4:   []string{"10.0.0.0/8", "192.168.0.0/16"},
			Action:    "accept",
		},
	}
	spec := nftRuleset("cl_fw_2", "198.18.0.3", "", rules)
	for _, want := range []string{
		"ip daddr 198.18.0.3 ip saddr { 10.0.0.0/8, 192.168.0.0/16 } tcp dport { 53, 8000-8100 } accept",
		"ip daddr 198.18.0.3 ip saddr { 10.0.0.0/8, 192.168.0.0/16 } udp dport { 53, 8000-8100 } accept",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("missing %q in:\n%s", want, spec)
		}
	}
	if strings.Contains(spec, "ip6 daddr") {
		t.Errorf("IPv4-only rule should not produce IPv6 matches:\n%s", spec)
	}
}

func TestNFTRulesetICMPPerFamily(t *testing.T) {
	rules := []runtime.FirewallRule{
		{Protocol: "icmp", SrcIPv4: []string{"AnyIPv4"}, SrcIPv6: []string{"AnyIPv6"}, Action: "accept"},
	}
	spec := nftRuleset("cl_fw_3", "198.18.0.4", "2001:db8::4", rules)
	for _, want := range []string{
		"ip daddr 198.18.0.4 meta l4proto icmp accept",
		"ip6 daddr 2001:db8::4 meta l4proto ipv6-icmp accept",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("missing %q in:\n%s", want, spec)
		}
	}
}

func TestNFTRulesetDropRuleAndFamilyScoping(t *testing.T) {
	rules := []runtime.FirewallRule{
		{Protocol: "tcp", DestPorts: []string{"25"}, SrcIPv4: []string{"203.0.113.0/24"}, Action: "drop"},
	}
	spec := nftRuleset("cl_fw_4", "198.18.0.5", "2001:db8::5", rules)
	if !strings.Contains(spec, "ip daddr 198.18.0.5 ip saddr 203.0.113.0/24 tcp dport 25 drop") {
		t.Errorf("missing IPv4 drop rule:\n%s", spec)
	}
	if strings.Contains(spec, "ip6 daddr 2001:db8::5 ip6 saddr") {
		t.Errorf("IPv4-only rule leaked into IPv6:\n%s", spec)
	}
	if !strings.Contains(spec, "ip6 daddr 2001:db8::5 drop") {
		t.Errorf("IPv6 terminal drop missing:\n%s", spec)
	}
}

func TestNFTSet(t *testing.T) {
	if got := nftSet([]string{"22"}); got != "22" {
		t.Fatalf("single: %q", got)
	}
	if got := nftSet([]string{"22", "80"}); got != "{ 22, 80 }" {
		t.Fatalf("multiple: %q", got)
	}
}

func TestNFTRulesetAnyProtocolWithPorts(t *testing.T) {
	rules := []runtime.FirewallRule{
		{Protocol: "any", DestPorts: []string{"53"}, SrcIPv4: []string{"AnyIPv4"}, Action: "accept"},
	}
	spec := nftRuleset("cl_fw_5", "198.18.0.6", "", rules)
	for _, want := range []string{
		"ip daddr 198.18.0.6 tcp dport 53 accept",
		"ip daddr 198.18.0.6 udp dport 53 accept",
	} {
		if !strings.Contains(spec, want) {
			t.Errorf("missing %q in:\n%s", want, spec)
		}
	}
	if strings.Contains(spec, "meta l4proto any") {
		t.Errorf("literal any leaked into nft:\n%s", spec)
	}
}
