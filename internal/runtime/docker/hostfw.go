package docker

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/stefansaftic/contalocal/internal/runtime"
)

const (
	fwHelperName  = "contalocal-fw-helper"
	fwHelperImage = "contalocal-fw-helper:latest"
	fwHelperLabel = "contalocal.firewall-helper"
	fwTablePrefix = "cl_fw_"
	// The helper runs in the host network namespace. NET_ADMIN is enough to
	// program nftables; the container needs no other capability.
	fwHelperDockerfile = `FROM alpine:3.20
RUN apk add --no-cache nftables
ENTRYPOINT ["sleep", "infinity"]
`
)

// ensureFirewallHelper builds and starts the host-netns nftables helper once.
// A failure is cached: retrying on every firewall change would be noisy and
// still fail on engines without host networking.
func (d *Driver) ensureFirewallHelper(ctx context.Context) error {
	d.fwMu.Lock()
	defer d.fwMu.Unlock()
	if d.fwReady {
		return nil
	}
	if d.fwErr != nil {
		return d.fwErr
	}
	if err := d.startFirewallHelper(ctx); err != nil {
		d.fwErr = err
		return err
	}
	d.fwReady = true
	return nil
}

func (d *Driver) startFirewallHelper(ctx context.Context) error {
	exists, err := d.c.ImageExists(ctx, fwHelperImage)
	if err != nil {
		return err
	}
	if !exists {
		log.Printf("docker runtime: building firewall helper image %s (first use, needs network)", fwHelperImage)
		ctxTar, err := fileTar("Dockerfile", fwHelperDockerfile, 0o644)
		if err != nil {
			return err
		}
		if err := d.c.Build(ctx, fwHelperImage, ctxTar); err != nil {
			return fmt.Errorf("build firewall helper image: %w", err)
		}
	}

	ci, err := d.c.Inspect(ctx, fwHelperName)
	switch {
	case IsNotFound(err):
		cfg := map[string]any{
			"Image":      fwHelperImage,
			"Entrypoint": []string{"sleep", "infinity"},
			"Labels":     map[string]string{fwHelperLabel: "true"},
			"HostConfig": map[string]any{
				"NetworkMode":   "host",
				"CapAdd":        []string{"NET_ADMIN"},
				"RestartPolicy": map[string]any{"Name": "no"},
			},
		}
		id, err := d.c.CreateContainer(ctx, fwHelperName, cfg)
		if err != nil {
			return fmt.Errorf("create firewall helper: %w", err)
		}
		if err := d.c.Start(ctx, id); err != nil {
			return fmt.Errorf("start firewall helper: %w", err)
		}
	case err != nil:
		return err
	case !ci.State.Running:
		if err := d.c.Start(ctx, ci.ID); err != nil {
			return fmt.Errorf("start firewall helper: %w", err)
		}
	}

	code, out, err := d.c.Exec(ctx, fwHelperName, nil, []string{"nft", "list", "tables"})
	if err != nil {
		return fmt.Errorf("firewall helper exec: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("firewall helper cannot list nftables (%d): %s", code, strings.TrimSpace(out))
	}
	return nil
}

// applyHostFirewall installs a per-instance nftables table outside the guest.
// The table matches the instance's public addresses in the host's output and
// forward paths, so it covers the edge proxy, published ports and SSH port
// mappings. Private-network (macvlan) traffic does not traverse these paths,
// which matches Contabo's documented cloud-firewall behaviour.
func (d *Driver) applyHostFirewall(ctx context.Context, id int64, rules []runtime.FirewallRule) error {
	if err := d.ensureFirewallHelper(ctx); err != nil {
		return err
	}
	ci, err := d.c.Inspect(ctx, cname(id))
	if IsNotFound(err) {
		return d.deleteFWTable(ctx, fwTable(id))
	}
	if err != nil {
		return err
	}
	table := fwTable(id)
	if len(rules) == 0 {
		return d.deleteFWTable(ctx, table)
	}
	ipv4, ipv6 := publicAddresses(ci)
	if ipv4 == "" && ipv6 == "" {
		return fmt.Errorf("instance %d has no public address", id)
	}
	spec := nftRuleset(table, ipv4, ipv6, rules)
	buf, err := fileTar("/tmp/"+table+".nft", spec, 0o644)
	if err != nil {
		return err
	}
	if err := d.c.CopyToContainer(ctx, fwHelperName, "/", buf); err != nil {
		return err
	}
	cmd := fmt.Sprintf("nft delete table inet %s 2>/dev/null || true; nft -f /tmp/%s.nft", table, table)
	code, out, err := d.c.Exec(ctx, fwHelperName, nil, []string{"sh", "-c", cmd})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("host firewall apply exited %d: %s", code, strings.TrimSpace(out))
	}
	return nil
}

func (d *Driver) removeHostFirewall(ctx context.Context, id int64) error {
	if d.firewallMode == "guest" {
		return nil
	}
	if _, err := d.c.Inspect(ctx, fwHelperName); IsNotFound(err) {
		return nil // no helper, so no host rules
	} else if err != nil {
		return err
	}
	if err := d.ensureFirewallHelper(ctx); err != nil {
		return err
	}
	return d.deleteFWTable(ctx, fwTable(id))
}

func (d *Driver) deleteFWTable(ctx context.Context, table string) error {
	cmd := fmt.Sprintf("nft delete table inet %s 2>/dev/null || true", table)
	code, out, err := d.c.Exec(ctx, fwHelperName, nil, []string{"sh", "-c", cmd})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("delete nft table %s exited %d: %s", table, code, strings.TrimSpace(out))
	}
	return nil
}

// reconcileHostFirewalls removes host tables for instances the API no longer
// knows, and removes every host table when the data plane is switched back to
// guest. It never builds the helper: a machine that has not used host mode
// must not download the helper image just to start.
func (d *Driver) reconcileHostFirewalls(ctx context.Context, k runtime.Known) error {
	if _, err := d.c.Inspect(ctx, fwHelperName); IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if err := d.ensureFirewallHelper(ctx); err != nil {
		return err
	}
	code, out, err := d.c.Exec(ctx, fwHelperName, nil, []string{"nft", "list", "tables"})
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("list nft tables exited %d: %s", code, strings.TrimSpace(out))
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "table" || fields[1] != "inet" || !strings.HasPrefix(fields[2], fwTablePrefix) {
			continue
		}
		table := fields[2]
		instanceID, err := strconv.ParseInt(strings.TrimPrefix(table, fwTablePrefix), 10, 64)
		if err != nil {
			continue
		}
		if d.firewallMode != "guest" && k.Instance != nil && k.Instance(instanceID) {
			continue
		}
		log.Printf("docker runtime: removing host firewall table %s", table)
		if err := d.deleteFWTable(ctx, table); err != nil {
			log.Printf("docker runtime: could not remove host firewall table %s: %v", table, err)
		}
	}
	return nil
}

func publicAddresses(ci ContainerInfo) (string, string) {
	n, ok := ci.NetworkSettings.Networks[edgeNetwork]
	if !ok {
		return "", ""
	}
	return n.IPAddress, n.GlobalIPv6Address
}

func fwTable(id int64) string { return fwTablePrefix + strconv.FormatInt(id, 10) }

// nftRuleset renders the host-side table. Established/related traffic is
// accepted first so return traffic for guest-initiated connections keeps
// working. The API's terminal block-all rule is represented by the final drop
// for the instance's public addresses, so it cannot be removed by a user rule.
func nftRuleset(table, ipv4, ipv6 string, rules []runtime.FirewallRule) string {
	var b strings.Builder
	fmt.Fprintf(&b, "table inet %s {\n", table)
	for _, chain := range []string{"output", "forward"} {
		fmt.Fprintf(&b, "  chain %s {\n", chain)
		fmt.Fprintf(&b, "    type filter hook %s priority 0; policy accept;\n", chain)
		if ipv4 != "" {
			fmt.Fprintf(&b, "    ip daddr %s ct state established,related accept\n", ipv4)
			for _, line := range nftRuleLines(4, ipv4, rules) {
				fmt.Fprintf(&b, "    %s\n", line)
			}
			fmt.Fprintf(&b, "    ip daddr %s drop\n", ipv4)
		}
		if ipv6 != "" {
			fmt.Fprintf(&b, "    ip6 daddr %s ct state established,related accept\n", ipv6)
			for _, line := range nftRuleLines(6, ipv6, rules) {
				fmt.Fprintf(&b, "    %s\n", line)
			}
			fmt.Fprintf(&b, "    ip6 daddr %s drop\n", ipv6)
		}
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func nftRuleLines(family int, ip string, rules []runtime.FirewallRule) []string {
	fam, anyToken := "ip", "AnyIPv4"
	if family == 6 {
		fam, anyToken = "ip6", "AnyIPv6"
	}
	var out []string
	for _, r := range rules {
		srcs := r.SrcIPv4
		if family == 6 {
			srcs = r.SrcIPv6
		}
		if len(srcs) == 0 {
			if len(r.SrcIPv4) > 0 || len(r.SrcIPv6) > 0 {
				continue // rule does not target this family
			}
			continue // terminal block-all rule, represented by the final drop
		}
		anySrc := false
		var cidrs []string
		for _, s := range srcs {
			if s == anyToken {
				anySrc = true
				continue
			}
			if s != "" {
				cidrs = append(cidrs, s)
			}
		}
		if !anySrc && len(cidrs) == 0 {
			continue
		}
		base := fmt.Sprintf("%s daddr %s", fam, ip)
		if !anySrc {
			base += " " + fam + " saddr " + nftSet(cidrs)
		}
		type variant struct {
			proto string
			ports []string
		}
		proto := r.Protocol
		if proto == "any" {
			proto = ""
		}
		var variants []variant
		switch {
		case len(r.DestPorts) == 0:
			variants = []variant{{proto, nil}}
		case proto == "":
			variants = []variant{{"tcp", r.DestPorts}, {"udp", r.DestPorts}}
		default:
			variants = []variant{{proto, r.DestPorts}}
		}
		action := "accept"
		if r.Action == "drop" {
			action = "drop"
		}
		for _, v := range variants {
			line := base
			switch v.proto {
			case "icmp":
				if family == 6 {
					line += " meta l4proto ipv6-icmp"
				} else {
					line += " meta l4proto icmp"
				}
			case "tcp", "udp":
				if len(v.ports) > 0 {
					line += " " + v.proto + " dport " + nftSet(v.ports)
				} else {
					line += " meta l4proto " + v.proto
				}
			case "":
				// any protocol
			default:
				line += " meta l4proto " + v.proto
			}
			out = append(out, line+" "+action)
		}
	}
	return out
}

func nftSet(items []string) string {
	if len(items) == 1 {
		return items[0]
	}
	return "{ " + strings.Join(items, ", ") + " }"
}
