package agent

import "github.com/cuihairu/cockpit/internal/protocol"

// capabilityAccess returns the contract permission status per capability type (P0 Agent contract
// first slice, 2026-11-21, see docs/design/agent-capability-contract.md §4).
//
// Classification follows the actual write surface of each Provider in internal/agent/rpc:
//   - writable: the write surface (create/modify/delete, push config, run commands, external
//     side effects); - readonly: pure observation / read-only queries.
//
// fail-closed: types not on the write surface (unknown capabilities, new detector types)
// default to readonly — the server rejects write actions accordingly. A capability upgrade
// must be added to the write surface at implementation time (libvirt read-only → its write slice).
func capabilityAccess(capType string) protocol.CapabilityAccess {
	switch capType {
	case // backup: pack archives into local/remote storage
		"backup",
		// file: remote file read/write
		"file",
		// proxy config surface: change config and reload
		"nginx-proxy",
		"traefik-proxy",
		// cron: write crontab
		"cron",
		// drift: detect drift and write the baseline config back
		"drift",
		// container/virtual machine/gateway management: lifecycle and config writes
		"docker-api",
		"docker",
		"pve-api",
		"openwrt",
		// oob: dispatch WOL magic packets, external side-effect action
		"oob",
		// job: unified execution channel (job.exec runs commands)
		"job":
		return protocol.CapabilityWritable
	default:
		// default readonly: observation surfaces such as nas/logs/virt-libvirt/probe plus unclassified capabilities
		return protocol.CapabilityReadonly
	}
}

// withCapabilityAccess fills the default permission status for a capability list and returns a
// new slice (the input backing array is untouched, so it never shares its underlying array with
// the registration payload). Entries with an existing Access keep it (explicit detector wins).
func withCapabilityAccess(caps []protocol.Capability) []protocol.Capability {
	out := make([]protocol.Capability, len(caps))
	copy(out, caps)
	for i := range out {
		if out[i].Access == "" {
			out[i].Access = capabilityAccess(out[i].Type)
		}
	}
	return out
}