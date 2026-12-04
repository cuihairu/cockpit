package inventory

import (
	"sort"
	"strings"

	"github.com/cuihairu/cockpit/internal/storage"
)

// CMDB consistency comparison (drift-design.md M6 D28-D29): inventory declaration (desired state)
// vs agent actual report (actual state, overwritten into the DB hostname/IP row at registration). Pure functions, no IO;
// the declared state is loaded by the caller from YAML.

// The four consistency states
const (
	ConsistencyOK           = "ok"
	ConsistencyMismatch     = "mismatch"
	ConsistencyUnregistered = "unregistered" // declared but absent from the DB (not yet online / declared before install)
	ConsistencyUndeclared   = "undeclared"   // present in the DB but not declared in YAML (CMDB completeness gap)
)

// AgentFacts is a hostname/IP fact snapshot for one side
type AgentFacts struct {
	Hostname string `json:"hostname,omitempty"`
	IP       string `json:"ip,omitempty"`
}

// ConsistencyMismatch is a field-level mismatch detail
type ConsistencyFieldMismatch struct {
	Field    string `json:"field"` // hostname | ip
	Declared string `json:"declared"`
	Actual   string `json:"actual"`
}

// AgentConsistency is the consistency result for a single agent
type AgentConsistency struct {
	ID       string                     `json:"id"`
	Status   string                     `json:"status"`
	Declared *AgentFacts                `json:"declared,omitempty"`
	Actual   *AgentFacts                `json:"actual,omitempty"`
	Mismatch []ConsistencyFieldMismatch `json:"mismatch,omitempty"`
}

// ConsistencySummary counts the four states
type ConsistencySummary struct {
	Total        int `json:"total"`
	OK           int `json:"ok"`
	Mismatch     int `json:"mismatch"`
	Unregistered int `json:"unregistered"`
	Undeclared   int `json:"undeclared"`
}

// ConsistencyReport is the full consistency report
type ConsistencyReport struct {
	Agents  []AgentConsistency `json:"agents"`
	Summary ConsistencySummary `json:"summary"`
}

// CompareAgents compares declarations with actual reports (D29): compares only when the declaration is non-empty;
// hostname is case-insensitive (DNS semantics), IP is an exact string match; results are stably sorted by id
func CompareAgents(inv *Inventory, agents []*storage.Agent) *ConsistencyReport {
	report := &ConsistencyReport{Agents: []AgentConsistency{}}
	declaredAgents := inv.GetAgents()

	actualByID := make(map[string]*storage.Agent, len(agents))
	for _, a := range agents {
		actualByID[a.ID] = a
	}

	seen := make(map[string]bool, len(declaredAgents))
	for id, loc := range declaredAgents {
		seen[id] = true
		declared := &AgentFacts{Hostname: strings.TrimSpace(loc.Hostname), IP: strings.TrimSpace(loc.IP)}
		ac := AgentConsistency{ID: id, Declared: declared}
		actual, exists := actualByID[id]
		if !exists {
			ac.Status = ConsistencyUnregistered
			report.Agents = append(report.Agents, ac)
			report.Summary.Unregistered++
			continue
		}
		ac.Actual = &AgentFacts{Hostname: strings.TrimSpace(actual.Hostname), IP: strings.TrimSpace(actual.IP)}
		if declared.Hostname != "" && !strings.EqualFold(declared.Hostname, ac.Actual.Hostname) {
			ac.Mismatch = append(ac.Mismatch, ConsistencyFieldMismatch{
				Field: "hostname", Declared: declared.Hostname, Actual: ac.Actual.Hostname,
			})
		}
		if declared.IP != "" && declared.IP != ac.Actual.IP {
			ac.Mismatch = append(ac.Mismatch, ConsistencyFieldMismatch{
				Field: "ip", Declared: declared.IP, Actual: ac.Actual.IP,
			})
		}
		if len(ac.Mismatch) > 0 {
			ac.Status = ConsistencyMismatch
			report.Summary.Mismatch++
		} else {
			ac.Status = ConsistencyOK
			report.Summary.OK++
		}
		report.Agents = append(report.Agents, ac)
	}

	for _, a := range agents {
		if seen[a.ID] {
			continue
		}
		report.Agents = append(report.Agents, AgentConsistency{
			ID:     a.ID,
			Status: ConsistencyUndeclared,
			Actual: &AgentFacts{Hostname: strings.TrimSpace(a.Hostname), IP: strings.TrimSpace(a.IP)},
		})
		report.Summary.Undeclared++
	}

	sort.Slice(report.Agents, func(i, j int) bool { return report.Agents[i].ID < report.Agents[j].ID })
	report.Summary.Total = len(report.Agents)
	return report
}
