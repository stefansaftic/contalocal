package addressing

import (
	"net"
	"testing"
)

func TestPublicIPv4(t *testing.T) {
	ip, gw := PublicIPv4(IDOffset + 1)
	if ip != "198.18.0.2" || gw != "198.18.0.1" {
		t.Fatalf("got %s via %s", ip, gw)
	}
	ip, _ = PublicIPv4(IDOffset + 251)
	if ip != "198.18.1.2" {
		t.Fatalf("second block = %s", ip)
	}
}

func TestPublicIPv6(t *testing.T) {
	_, subnet, err := net.ParseCIDR(PublicIPv6Subnet)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for n := int64(1); n <= 300; n++ {
		a := PublicIPv6(IDOffset + n)
		ip := net.ParseIP(a)
		if ip == nil || ip.To4() != nil {
			t.Fatalf("%d: %q is not IPv6", n, a)
		}
		if !subnet.Contains(ip) {
			t.Fatalf("%d: %s outside %s", n, a, PublicIPv6Subnet)
		}
		if ip.Equal(net.ParseIP("2001:db8::1")) {
			t.Fatalf("%d: collides with the gateway", n)
		}
		if seen[a] {
			t.Fatalf("%d: duplicate %s", n, a)
		}
		seen[a] = true
	}
}
