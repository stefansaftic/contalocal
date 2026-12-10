package firewalls

import "testing"

func TestConvertAcceptsAnyProtocol(t *testing.T) {
	proto, action, status := "any", "accept", "active"
	rules := []rule{{
		Protocol:  &proto,
		DestPorts: []string{"53"},
		SrcCidr:   &srcCidr{IPv4: []string{"AnyIPv4"}},
		Action:    &action,
		Status:    &status,
	}}
	out, err := convert(rules)
	if err != "" {
		t.Fatalf("convert: %s", err)
	}
	// The caller's rule plus the API's permanent block-all rule.
	if len(out) != 2 {
		t.Fatalf("got %d rules, want 2: %v", len(out), out)
	}
}
