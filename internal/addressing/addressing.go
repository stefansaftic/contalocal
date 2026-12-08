// Package addressing derives the emulated public addresses of an instance.
//
// The public IPv4 space is the RFC 2544 benchmarking range and IPv6 uses the
// documentation prefix, so nothing here can collide with a real host on the
// network. Both families use stable per-instance addresses, the way the real
// provider assigns each VPS its own public addresses.
package addressing

import (
	"fmt"
	"net"
)

const (
	// IDOffset is the first instance's id: the emulator keeps the provider's
	// scheme where the first instance is 100000001.
	IDOffset = 100000000

	// PublicSubnet is the emulated public IPv4 network (RFC 2544 range).
	PublicSubnet = "198.18.0.0/16"
	// PublicIPv6Subnet is the emulated public IPv6 network (documentation
	// prefix). Instances are addressed inside this /64.
	PublicIPv6Subnet = "2001:db8::/64"
)

// PublicIPv4 returns the instance's public IPv4 address and gateway.
func PublicIPv4(id int64) (ip, gateway string) {
	n := id - IDOffset
	return fmt.Sprintf("198.18.%d.%d", (n/250)%250, 1+n%250),
		fmt.Sprintf("198.18.%d.1", (n/250)%250)
}

// PublicIPv6 returns the instance's public IPv6 address. The instance number
// sits in the lowest 32 bits, offset by one so it never collides with the
// network gateway (2001:db8::1).
func PublicIPv6(id int64) string {
	n := uint32(id - IDOffset + 1)
	ip := make(net.IP, net.IPv6len)
	// 2001:db8::/32, the documentation prefix.
	ip[0], ip[1], ip[2], ip[3] = 0x20, 0x01, 0x0d, 0xb8
	ip[12], ip[13], ip[14], ip[15] = byte(n>>24), byte(n>>16), byte(n>>8), byte(n)
	return ip.String()
}
