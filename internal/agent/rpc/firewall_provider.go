package rpc

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

// ============ Firewall Provider ============
//
// Read-only firewall ruleset snapshot (see docs/guide/firewall-design.md):
// prefer nft -j list ruleset, fall back to iptables-save /
// ip6tables-save when nft is unavailable (D2/D4); missing tools or read failure
// return available=false + reason (D8), not an error; whitelist field flat structure (D5).

const (
	// firewallReadTimeout read command timeout (D4)
	firewallReadTimeout = 10 * time.Second
	// firewallTotalTimeout overall bound for the whole RPC
	firewallTotalTimeout = 30 * time.Second
	// firewallMaxOutput output size limit (D4): nft over the limit only returns meta, no parsing
	// (oversized JSON cannot be safely half-parsed), iptables truncates at a line boundary
	firewallMaxOutput = 4 << 20
)

// command names / probing made into variables only for test injectability
var (
	firewallNftBin       = "nft"
	firewallIptablesBin  = "iptables"
	firewallIptablesSave = "iptables-save"
	firewallIp6Save      = "ip6tables-save"
	firewallLookPathFn   = exec.LookPath
	// iptablesVersionRe extracts the variant: iptables v1.8.9 (nf_tables)
	iptablesVersionRe = regexp.MustCompile(`\((nf_tables|legacy)\)`)
)

// FirewallProvider firewall ruleset observation, mounted under the firewall capability (D1)
type FirewallProvider struct {
	run Commander
}

// NewFirewallProvider creates the provider; when run is nil, real command execution is used
func NewFirewallProvider(run Commander) *FirewallProvider {
	if run == nil {
		run = defaultCommander
	}
	return &FirewallProvider{run: run}
}

// Type RPC provider type (firewall capability)
func (p *FirewallProvider) Type() string { return "firewall" }

// Call RPC dispatch
func (p *FirewallProvider) Call(action string, _ map[string]interface{}) (interface{}, error) {
	if action != "status" {
		return nil, fmt.Errorf("unsupported action %q", action)
	}
	return p.readFirewall()
}

// readFirewall dual backend selection + read orchestration (D2)
func (p *FirewallProvider) readFirewall() (interface{}, error) {
	ctx, cancel := context.WithTimeout(context.Background(), firewallTotalTimeout)
	defer cancel()

	hasNft := p.hasBin(firewallNftBin)
	hasIpt := p.hasBin(firewallIptablesBin)
	if !hasNft && !hasIpt {
		return map[string]interface{}{
			"available": false, "backend": "",
			"tables": []firewallTable{}, "totalRules": 0, "truncated": false,
		}, nil
	}

	if hasNft {
		if resp, ok := p.readNft(ctx); ok {
			return resp, nil
		}
		// nft present but the read failed: fall back to iptables (possibly missing nftables kernel
		// components, permission differences, etc.); only when both fail is available=false (D2)
	}

	resp := p.readIptables(ctx, hasIpt)
	return resp, nil
}

// readNft reads nftables; on failure returns ok=false to take the fallback
func (p *FirewallProvider) readNft(ctx context.Context) (map[string]interface{}, bool) {
	cmdCtx, cancel := context.WithTimeout(ctx, firewallReadTimeout)
	defer cancel()

	out, stderr, err := p.run(cmdCtx, firewallNftBin, "-j", "list", "ruleset")
	if err != nil {
		return nil, false
	}
	resp := map[string]interface{}{
		"available": true, "backend": "nftables",
		"backendVersion": p.binVersion(firewallNftBin),
		"tables":         []firewallTable{}, "totalRules": 0, "truncated": false,
	}
	if len(out) > firewallMaxOutput {
		// an oversized ruleset is not half-parsed: only meta is returned (D4), the error message carries the raw stderr
		resp["truncated"] = true
		resp["error"] = fmt.Sprintf("ruleset output %d bytes exceeds %d limit, summary only",
			len(out), firewallMaxOutput)
		_ = stderr
		return resp, true
	}
	tables, total, perr := parseNftRuleset(out)
	if perr != nil {
		resp["available"] = false
		resp["error"] = perr.Error()
		return resp, true
	}
	resp["tables"] = tables
	resp["totalRules"] = total
	return resp, true
}

// readIptables reads via iptables-save (v4 + optional v6)
func (p *FirewallProvider) readIptables(ctx context.Context, hasIpt bool) map[string]interface{} {
	resp := map[string]interface{}{
		"available": true, "backend": "iptables",
		"iptablesVariant": p.iptablesVariant(),
		"tables":          []firewallTable{}, "totalRules": 0, "truncated": false,
	}
	if !hasIpt {
		resp["available"] = false
		resp["error"] = "no firewall read tool available"
		return resp
	}

	var errs []string
	total := 0
	tables := []firewallTable{}
	truncated := false

	// v4 is mandatory; failure makes the whole packet unavailable. v6 is best effort, missing/failing is silently omitted
	tables4, total4, trunc, err := p.readSave(ctx, firewallIptablesSave, "ipv4")
	if err != nil {
		resp["available"] = false
		resp["error"] = firewallErrSummary(err)
		return resp
	}
	tables = append(tables, tables4...)
	total += total4
	truncated = truncated || trunc

	if _, err := firewallLookPathFn(firewallIp6Save); err == nil {
		tables6, total6, trunc6, err6 := p.readSave(ctx, firewallIp6Save, "ipv6")
		if err6 != nil {
			errs = append(errs, "ip6tables: "+firewallErrSummary(err6))
		} else {
			tables = append(tables, tables6...)
			total += total6
			truncated = truncated || trunc6
		}
	}
	if len(errs) > 0 {
		resp["error"] = strings.Join(errs, "; ")
	}
	resp["tables"] = tables
	resp["totalRules"] = total
	resp["truncated"] = truncated
	return resp
}

// readSave reads a single save command + truncation semantics (D4: truncate at a line boundary)
func (p *FirewallProvider) readSave(ctx context.Context, bin, family string) ([]firewallTable, int, bool, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, firewallReadTimeout)
	defer cancel()

	out, stderr, err := p.run(cmdCtx, bin)
	if err != nil {
		return nil, 0, false, fmt.Errorf("%s: %s", bin, firewallErrSummary(stderr, err))
	}
	truncated := false
	if len(out) > firewallMaxOutput {
		// truncate at a line boundary: drop the trailing half line to avoid parsing a broken line
		cut := out[:firewallMaxOutput]
		if nl := strings.LastIndexByte(string(cut), '\n'); nl > 0 {
			cut = cut[:nl]
		}
		out = cut
		truncated = true
	}
	tables, total := parseIptablesSave(out, family)
	return tables, total, truncated, nil
}

// iptablesVariant the (nf_tables)/(legacy) from iptables --version, empty when unavailable
func (p *FirewallProvider) iptablesVariant() string {
	cmdCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _, err := p.run(cmdCtx, firewallIptablesBin, "--version")
	if err != nil {
		return ""
	}
	if m := iptablesVersionRe.FindSubmatch(out); len(m) > 1 {
		return string(m[1])
	}
	return ""
}

// binVersion the first-line version string (for display, empty on parse failure)
func (p *FirewallProvider) binVersion(bin string) string {
	cmdCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _, err := p.run(cmdCtx, bin, "--version")
	if err != nil {
		return ""
	}
	line := strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	if len(line) > 80 {
		line = line[:80]
	}
	return line
}

// hasBin LookPath probe
func (p *FirewallProvider) hasBin(bin string) bool {
	_, err := firewallLookPathFn(bin)
	return err == nil
}

// firewallErrSummary error summary (stderr first line preferred, length controlled)
func firewallErrSummary(parts ...any) string {
	for _, part := range parts {
		switch v := part.(type) {
		case []byte:
			if s := strings.TrimSpace(string(v)); s != "" {
				return truncateFirewallErr(s)
			}
		case error:
			if v != nil {
				return truncateFirewallErr(v.Error())
			}
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return truncateFirewallErr(s)
			}
		}
	}
	return "unknown firewall error"
}

func truncateFirewallErr(s string) string {
	s = strings.SplitN(s, "\n", 2)[0]
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
