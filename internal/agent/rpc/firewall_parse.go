package rpc

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// ============ Firewall ruleset parsing ============
//
// docs/guide/firewall-design.md D5/D7: output is a whitelist flat rules list,
// raw JSON is not passed through; the `cockpit:` comment prefix identifies rules
// owned by cockpit (D7, mechanism reserved — cockpit currently creates no rules).

// cockpitCommentPrefix comment prefix for rules owned by cockpit (D7)
const cockpitCommentPrefix = "cockpit:"

type firewallRule struct {
	Handle         int    `json:"handle,omitempty"`
	Text           string `json:"text"`
	Packets        uint64 `json:"packets,omitempty"`
	Bytes          uint64 `json:"bytes,omitempty"`
	OwnedByCockpit bool   `json:"ownedByCockpit"`
}

type firewallChain struct {
	Name   string         `json:"name"`
	Policy string         `json:"policy,omitempty"`
	Rules  []firewallRule `json:"rules"`
}

type firewallTable struct {
	Family string          `json:"family"`
	Name   string          `json:"name"`
	Chains []firewallChain `json:"chains"`
}

// ---------- nftables (nft -j list ruleset) ----------

// parseNftRuleset parses nft -j JSON output into a flat table/chain/rule structure.
// The nftables top level is an object array (metainfo/table/chain/rule interleaved),
// chains/rules are reattached via family+table(+chain) names.
func parseNftRuleset(out []byte) ([]firewallTable, int, error) {
	var doc struct {
		Nftables []map[string]json.RawMessage `json:"nftables"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return nil, 0, fmt.Errorf("invalid nft json: %w", err)
	}

	type tableKey struct{ family, name string }
	tables := make([]firewallTable, 0, 8)
	tableIdx := map[tableKey]int{}
	chains := map[tableKey]map[string]*firewallChain{}
	total := 0

	// collect chain metadata first, attach rules later (nft output does not guarantee chain comes before rule)
	type chainKey struct{ family, table, name string }
	chainMeta := map[chainKey]*firewallChain{}

	for _, obj := range doc.Nftables {
		if raw, ok := obj["table"]; ok {
			var t struct {
				Family string `json:"family"`
				Name   string `json:"name"`
			}
			if json.Unmarshal(raw, &t) == nil && t.Name != "" {
				key := tableKey{t.Family, t.Name}
				if _, dup := tableIdx[key]; !dup {
					tableIdx[key] = len(tables)
					tables = append(tables, firewallTable{Family: t.Family, Name: t.Name})
					chains[key] = map[string]*firewallChain{}
				}
			}
			continue
		}
		if raw, ok := obj["chain"]; ok {
			var c struct {
				Family string `json:"family"`
				Table  string `json:"table"`
				Name   string `json:"name"`
				Policy string `json:"policy"`
			}
			if json.Unmarshal(raw, &c) == nil && c.Name != "" {
				meta := &firewallChain{Name: c.Name, Policy: strings.ToLower(c.Policy)}
				chainMeta[chainKey{c.Family, c.Table, c.Name}] = meta
			}
			continue
		}
		if raw, ok := obj["rule"]; ok {
			r, err := parseNftRule(raw)
			if err != nil {
				continue // skip a single bad rule object, do not blow up the whole packet (same rule as smart D5)
			}
			key := chainKey{r.family, r.table, r.chain}
			meta := chainMeta[key]
			if meta == nil {
				// orphan rule with no chain header: synthesize an implicit chain
				meta = &firewallChain{Name: r.chain}
				chainMeta[key] = meta
			}
			meta.Rules = append(meta.Rules, r.rule)
			total++
		}
	}

	// reattach metadata to the table structure, sort chain names stably so output is diffable
	for ck, meta := range chainMeta {
		tk := tableKey{ck.family, ck.table}
		idx, ok := tableIdx[tk]
		if !ok {
			idx = len(tables)
			tableIdx[tk] = idx
			tables = append(tables, firewallTable{Family: ck.family, Name: ck.table})
			chains[tk] = map[string]*firewallChain{}
		}
		chains[tk][ck.name] = meta
	}
	for key, idx := range tableIdx {
		names := make([]string, 0, len(chains[key]))
		for name := range chains[key] {
			names = append(names, name)
		}
		sort.Strings(names)
		tables[idx].Chains = make([]firewallChain, 0, len(names))
		for _, name := range names {
			tables[idx].Chains = append(tables[idx].Chains, *chains[key][name])
		}
	}
	return tables, total, nil
}

// nftParsedRule intermediate state during parsing (locate chain + carry result)
type nftParsedRule struct {
	family, table, chain string
	rule                 firewallRule
}

// parseNftRule a single rule: the expr array is rendered into a space-joined summary text (D5)
func parseNftRule(raw json.RawMessage) (nftParsedRule, error) {
	var r struct {
		Family  string           `json:"family"`
		Table   string           `json:"table"`
		Chain   string           `json:"chain"`
		Handle  int              `json:"handle"`
		Comment string           `json:"comment"`
		Expr    []map[string]any `json:"expr"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nftParsedRule{}, err
	}

	var parts []string
	var pkts, bytes uint64
	for _, expr := range r.Expr {
		for kind, body := range expr {
			b, _ := body.(map[string]any)
			switch kind {
			case "counter":
				pkts, bytes = counterValues(b)
			case "match":
				if s := renderNftMatch(b); s != "" {
					parts = append(parts, s)
				}
			case "verdict":
				parts = append(parts, renderNftVerdict(b))
			case "immediate":
				parts = append(parts, renderNftImmediate(b))
			default:
				// limit/log/masquerade/reject/…: kind is the semantic token
				parts = append(parts, kind)
			}
		}
	}
	rule := firewallRule{
		Handle:  r.Handle,
		Text:    strings.Join(parts, " "),
		Packets: pkts,
		Bytes:   bytes,
	}
	if strings.HasPrefix(r.Comment, cockpitCommentPrefix) {
		rule.OwnedByCockpit = true
		if r.Comment != "" {
			rule.Text = strings.TrimSpace(rule.Text + " # " + r.Comment)
		}
	}
	return nftParsedRule{family: r.Family, table: r.Table, chain: r.Chain, rule: rule}, nil
}

// counterValues extracts packet/byte counts from a counter expression
func counterValues(b map[string]any) (uint64, uint64) {
	toU64 := func(v any) uint64 {
		switch n := v.(type) {
		case float64:
			return uint64(n)
		case string:
			var out uint64
			fmt.Sscanf(n, "%d", &out)
			return out
		}
		return 0
	}
	if b == nil {
		return 0, 0
	}
	return toU64(b["packets"]), toU64(b["bytes"])
}

// renderNftMatch renders a match expression: payload/meta left value + op + right value
func renderNftMatch(b map[string]any) string {
	if b == nil {
		return ""
	}
	op, _ := b["op"].(string)
	var left, right string
	if l, ok := b["left"].(map[string]any); ok {
		if p, ok := l["payload"].(map[string]any); ok {
			proto, _ := p["protocol"].(string)
			field, _ := p["field"].(string)
			left = strings.TrimSpace(proto + " " + field)
		} else if m, ok := l["meta"].(map[string]any); ok {
			key, _ := m["key"].(string)
			left = key
		} else if ct, ok := l["ct"].(map[string]any); ok {
			key, _ := ct["key"].(string)
			left = "ct " + key
		}
	}
	right = renderNftValue(b["right"])
	if left == "" && right == "" {
		return ""
	}
	if op == "" {
		op = "=="
	}
	return strings.TrimSpace(left + " " + op + " " + right)
}

// renderNftValue right value: scalar/array/set all converted to readable text
func renderNftValue(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	case float64:
		return strings.TrimSuffix(fmt.Sprintf("%v", t), ".0")
	case []any:
		items := make([]string, 0, len(t))
		for _, item := range t {
			items = append(items, renderNftValue(item))
		}
		return "{" + strings.Join(items, ", ") + "}"
	case map[string]any:
		if set, ok := t["set"].([]any); ok {
			return renderNftValue(set)
		}
		if interval, ok := t["interval"].([]any); ok {
			return renderNftValue(interval)
		}
		return "set"
	}
	return fmt.Sprintf("%v", v)
}

// renderNftVerdict verdict/jump/goto expressions
func renderNftVerdict(b map[string]any) string {
	if b == nil {
		return ""
	}
	if code, ok := b["code"].(string); ok {
		return code
	}
	if target, ok := b["target"].(string); ok {
		return "jump " + target
	}
	return "verdict"
}

// renderNftImmediate immediate expressions: data may be a verdict or a scalar
func renderNftImmediate(b map[string]any) string {
	if b == nil {
		return ""
	}
	data, ok := b["data"].(map[string]any)
	if !ok {
		return renderNftValue(b["data"])
	}
	if verdict, ok := data["verdict"].(map[string]any); ok {
		return renderNftVerdict(verdict)
	}
	return renderNftValue(data)
}

// ---------- iptables (iptables-save / ip6tables-save text) ----------

// parseIptablesSave parses iptables-save text; the family marker v4/v6 is passed
// by the caller (iptables-save="ipv4", ip6tables-save="ipv6"). Line-based format:
//
//	*table / :CHAIN POLICY [pkts:bytes] / -A CHAIN rule body / COMMIT
func parseIptablesSave(out []byte, family string) ([]firewallTable, int) {
	tables := make([]firewallTable, 0, 4)
	var cur *firewallTable
	chainIdx := map[string]int{}
	total := 0

	flush := func() {
		cur = nil
		chainIdx = map[string]int{}
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case strings.HasPrefix(line, "*"):
			tables = append(tables, firewallTable{Family: family, Name: line[1:]})
			cur = &tables[len(tables)-1]
			chainIdx = map[string]int{}
		case cur == nil:
			// COMMIT / blank lines / misc before entering any table
		case strings.HasPrefix(line, ":"):
			rest := strings.TrimPrefix(line, ":")
			name := rest
			policy := ""
			if sp := strings.IndexByte(rest, ' '); sp > 0 {
				name = rest[:sp]
				policy = strings.TrimSpace(rest[sp+1:])
				if br := strings.IndexByte(policy, '['); br > 0 {
					policy = strings.TrimSpace(policy[:br])
				}
				policy = strings.ToLower(policy)
				if policy == "-" { // custom chain has no policy (iptables-save records it as -)
					policy = ""
				}
			}
			chainIdx[name] = len(cur.Chains)
			cur.Chains = append(cur.Chains, firewallChain{Name: name, Policy: policy})
		case strings.HasPrefix(line, "-A "):
			rest := strings.TrimPrefix(line, "-A ")
			sp := strings.IndexByte(rest, ' ')
			if sp <= 0 {
				continue
			}
			chainName := rest[:sp]
			body := strings.TrimSpace(rest[sp+1:])
			rule := firewallRule{Text: body}
			if strings.Contains(body, `--comment "cockpit:`) ||
				strings.Contains(body, `--comment cockpit:`) {
				rule.OwnedByCockpit = true
			}
			idx, ok := chainIdx[chainName]
			if !ok {
				idx = len(cur.Chains)
				chainIdx[chainName] = idx
				cur.Chains = append(cur.Chains, firewallChain{Name: chainName})
			}
			cur.Chains[idx].Rules = append(cur.Chains[idx].Rules, rule)
			total++
		case strings.HasPrefix(line, "COMMIT"):
			flush()
		}
	}
	return tables, total
}
