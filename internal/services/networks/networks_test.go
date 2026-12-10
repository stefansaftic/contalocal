package networks

import "testing"

func TestCIDRUsesPoolAndBlockIndex(t *testing.T) {
	cases := []struct {
		n    int64
		pool string
		want string
	}{
		{1, "198.19.0.0/16", "198.19.0.0/22"},
		{2, "198.19.0.0/16", "198.19.4.0/22"},
		{1, "10.0.0.0/8", "10.0.0.0/22"},
		{2, "10.0.0.0/8", "10.0.4.0/22"},
		{1, "", "198.19.0.0/22"},
		{1, "not-a-cidr", "198.19.0.0/22"},
	}
	for _, c := range cases {
		if got := cidr(c.n, c.pool); got != c.want {
			t.Errorf("cidr(%d, %q) = %q, want %q", c.n, c.pool, got, c.want)
		}
	}
}

func TestGatewayIsNetworkAddress(t *testing.T) {
	if got := gateway("198.19.0.0/22"); got != "198.19.0.0" {
		t.Fatalf("gateway = %q, want network address", got)
	}
}

func TestNextIPStartsAtOne(t *testing.T) {
	if got := nextIP("198.19.0.0/22", nil); got != "198.19.0.1" {
		t.Fatalf("first IP = %q, want .1", got)
	}
	used := map[int64]string{1: "198.19.0.1"}
	if got := nextIP("198.19.0.0/22", used); got != "198.19.0.2" {
		t.Fatalf("second IP = %q, want .2", got)
	}
}
