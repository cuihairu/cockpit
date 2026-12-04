// Package register handles registration/onboarding (agent-core ① general capability layer): ID derivation,
// registration payload assembly, first-packet direct write, waiting for the response, and the release callback. Platform facts (machine-id/IP/virtualization)
// and transport are injected by the assembler (those probes live on the plugin host side, and before P4 platform-layer consolidation the Agent supplies
// them); core has zero business logic and zero platform branching. Depending on internal/protocol is a whitelisted exception.
package register

import (
	"fmt"
	"log"
	"os"
	"time"

	"github.com/cuihairu/cockpit/internal/protocol"
)

// Config is the static registration configuration (the registration projection of Agent Config).
type Config struct {
	AgentID  string
	Bias     int
	Secret   string
	Region   string
	Zone     string
	Labels   map[string]interface{}
	Metadata map[string]interface{}
	Version  string
}

// Facts is the platform-facts injection port: machine-id derivation / IP / virtualization detection stay on the host side,
// here only the results are consumed.
type Facts struct {
	MachineID      func() string
	PublicIP       func() string
	LocalIPs       func() []string
	Virtualization func() interface{}
}

// Registrar performs registration/onboarding.
type Registrar struct {
	cfg   Config
	facts Facts

	// write is the registration first-packet direct write (goes through the unified upstream WriteNow: the release gate does not release until registration completes)
	write func(*protocol.Message) error
	// readResp waits for the registration response (the assembler snapshots conn under lock before reading—Stop/reconnect can
	// concurrently set conn to nil, and a bare read would pass nil into ReadMessage causing a panic)
	readResp func() (*protocol.Message, error)
	// onAccepted is the release callback after registration is accepted
	onAccepted func()
	// onResp is the registration response payload callback (nil safe): the server delivers bootstrap configuration
	// with the response (e.g. vault NAS targets, vault-design.md V6)
	onResp func(map[string]any)
}

// New assembles the registrar.
func New(cfg Config, facts Facts,
	write func(*protocol.Message) error,
	readResp func() (*protocol.Message, error),
	onAccepted func(),
	onResp func(map[string]any)) *Registrar {
	return &Registrar{cfg: cfg, facts: facts, write: write, readResp: readResp, onAccepted: onAccepted, onResp: onResp}
}

// DeriveID derives the ID: an explicit ID takes priority (bias appends a suffix); otherwise the first 8
// characters of machine-id + hostname (unchanged across reboots); without machine-id it falls back to hostname+random (changes on every
// restart); bias always appends a suffix.
func DeriveID(cfg Config, machineID string, hostname string) string {
	if cfg.AgentID != "" {
		if cfg.Bias > 0 {
			return fmt.Sprintf("%s-%d", cfg.AgentID, cfg.Bias)
		}
		return cfg.AgentID
	}
	id := ""
	if machineID != "" {
		// take the first 8 characters of machine-id, readable enough and sufficiently distinctive
		if len(machineID) > 8 {
			machineID = machineID[:8]
		}
		id = fmt.Sprintf("agent-%s-%s", hostname, machineID)
	} else {
		id = protocol.GenerateIDWithPrefix("agent-" + hostname)
	}
	if cfg.Bias > 0 {
		id = fmt.Sprintf("%s-%d", id, cfg.Bias)
	}
	return id
}

// DetectLocation resolves location: cfg values take priority, falling back to the environment variables
// COCKPIT_REGION/COCKPIT_ZONE, and finally unknown/unknown.
func DetectLocation(cfg Config) protocol.Location {
	loc := protocol.Location{
		Region: cfg.Region,
		Zone:   cfg.Zone,
	}
	if loc.Region == "" {
		if region := os.Getenv("COCKPIT_REGION"); region != "" {
			loc.Region = region
		} else {
			loc.Region = "unknown"
		}
	}
	if loc.Zone == "" {
		if zone := os.Getenv("COCKPIT_ZONE"); zone != "" {
			loc.Zone = zone
		} else {
			loc.Zone = "unknown"
		}
	}
	return loc
}

// Register assembles the registration payload, writes the first packet directly, and waits for the response; it invokes onAccepted once accepted.
// It returns the derived ID and location (the assembler stores them in its own fields for heartbeat reuse).
func (r *Registrar) Register(startedAt time.Time, caps []protocol.Capability,
	services []protocol.RemoteServicePayload) (string, protocol.Location, error) {
	hostname, _ := os.Hostname()
	mid := ""
	if r.facts.MachineID != nil {
		mid = r.facts.MachineID()
	}
	id := DeriveID(r.cfg, mid, hostname)
	loc := DetectLocation(r.cfg)

	// the platform-facts injection port is optional (a lenient assembly surface: minimal assembly only needs write/readResp)
	var ip string
	if r.facts.PublicIP != nil {
		ip = r.facts.PublicIP()
	}
	var ips []string
	if r.facts.LocalIPs != nil {
		ips = r.facts.LocalIPs()
	}
	var virt interface{}
	if r.facts.Virtualization != nil {
		virt = r.facts.Virtualization()
	}

	payload := map[string]any{
		"agentId":        id,
		"secret":         r.cfg.Secret,
		"location":       loc,
		"capabilities":   caps,
		"hostname":       hostname,
		"ip":             ip,
		"localIps":       ips,
		"virtualization": virt,
		"labels":         r.cfg.Labels,
		"metadata":       r.cfg.Metadata,
		// version / process start time / service surface: the metadata column of the host list and the data source of the protocol entry
		// (previously only a start-time snapshot was carried inside capabilities, so services opened at runtime were
		// not reflected)
		"version":   r.cfg.Version,
		"startedAt": startedAt.Unix(),
		"services":  services,
	}

	// derived results are returned alongside the error: the original agent.register semantics are that ID/location are settled before the first packet
	// is written directly (callers can still read them after a write failure), so keep it consistent
	if err := r.write(protocol.NewMessage(protocol.MessageTypeRegister, payload)); err != nil {
		return id, loc, err
	}

	log.Printf("Registered as agent: %s at %s/%s", id, loc.Region, loc.Zone)

	resp, err := r.readResp()
	if err != nil {
		return id, loc, err
	}
	if resp.Type != protocol.MessageTypeRegister {
		return id, loc, fmt.Errorf("expected register response, got: %s", resp.Type)
	}

	if r.onResp != nil {
		r.onResp(resp.Payload)
	}
	if r.onAccepted != nil {
		r.onAccepted()
	}
	log.Printf("Registration accepted")
	return id, loc, nil
}
