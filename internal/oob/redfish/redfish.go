// Package redfish implements the Redfish probe line of the OOB unified Provider (server line,
// docs/review/oob-management-2026-10-20.md rollout tracking P0 item 2, foundation
// docs/design/bmc-capabilities.md).
//
// Slice boundary: read-only discovery probing only (service root + System/Manager/Bios resource verification),
// using the standard-library HTTP client + httptest contract tests to lock semantics; the protocol stack (gofish/bmclib) and
// credential surface (vault reference → Basic/Session auth), power and other operation surfaces land with bmc-capabilities
// §7's BMC-B3/B4 batches, and are not self-built quirks in this slice.
package redfish

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/cuihairu/cockpit/internal/oob"
)

// Name is this Provider's name in the registry.
const Name = "redfish"

// probeTimeout follows the service root probe timeout convention of the bmc-capabilities §1 dual-stack policy.
const probeTimeout = 2 * time.Second

// Options probe configuration.
type Options struct {
	// Client is injectable (tests use an httptest server over http); when nil, the default client is used.
	Client *http.Client
}

// Provider the Redfish probe line.
type Provider struct {
	client *http.Client
}

// New constructs the Redfish Provider.
func New(opts Options) *Provider {
	if opts.Client == nil {
		opts.Client = &http.Client{Timeout: probeTimeout}
	}
	return &Provider{client: opts.Client}
}

// Name implements oob.Provider.
func (p *Provider) Name() string { return Name }

// refLink is a Redfish @odata.id reference.
type refLink struct {
	OdataID string `json:"@odata.id"`
}

// serviceRoot takes only the fields used in this slice (extra fields are ignored, forward compatible).
type serviceRoot struct {
	RedfishVersion string  `json:"RedfishVersion"`
	Product        string  `json:"Product"`
	Systems        refLink `json:"Systems"`
	Managers       refLink `json:"Managers"`
}

type collection struct {
	Members []refLink `json:"Members"`
}

// computerSystem the read-only surface: C1 power state + C2 Reset action existence + Bios/Boot links.
type computerSystem struct {
	PowerState string `json:"PowerState"`
	Actions    struct {
		Reset json.RawMessage `json:"#ComputerSystem.Reset"`
	} `json:"Actions"`
	Bios refLink         `json:"Bios"`
	Boot json.RawMessage `json:"Boot"`
}

// manager takes only the C6 hardware inventory surface to confirm the resource is present (fields kept for the record, projected later in the quirk slice).
type manager struct {
	Model           string `json:"Model"`
	FirmwareVersion string `json:"FirmwareVersion"`
}

// Probe performs one Redfish read-only discovery against the target:
//   - transport failure / non-2xx / missing RedfishVersion → error (not a Redfish service or unreachable);
//   - 401/403 → the service is present but the credential surface is not wired; when the tri-state cannot be judged, do not judge: record the empty capability set truthfully, not an error;
//   - other sub-resource failures only lower the corresponding capability's reachable, without breaking the probe (per-resource degradation,
//     the service root threshold is not relaxed).
//
// All three capability states are produced from the response fields; capabilities lacking evidence are not guessed (review red line: vendor claims are not filled in directly).
func (p *Provider) Probe(ctx context.Context, target oob.Target) (oob.DeviceInfo, error) {
	origin := target.Address
	if !strings.Contains(origin, "://") {
		origin = "https://" + origin // test injection goes over http; production BMC defaults to HTTPS (§5.2 TLS check)
	}
	origin = strings.TrimRight(origin, "/")

	info := oob.DeviceInfo{Provider: Name, Capabilities: map[oob.Capability]oob.State{}}

	var root serviceRoot
	status, err := p.getJSON(ctx, origin+"/redfish/v1", &root)
	if err != nil {
		if status == http.StatusUnauthorized || status == http.StatusForbidden {
			return info, nil // service reachable, credentials not wired: if it cannot be judged, do not judge
		}
		if status != 0 {
			return oob.DeviceInfo{}, fmt.Errorf("redfish: not a redfish service (root status %d)", status)
		}
		return oob.DeviceInfo{}, fmt.Errorf("redfish: %w", err)
	}
	if root.RedfishVersion == "" {
		return oob.DeviceInfo{}, fmt.Errorf("redfish: service root lacks RedfishVersion, not a redfish service")
	}
	info.Discovered = true

	// Systems → compute systems: the evidence surface for power/bios/boot
	if link := root.Systems.OdataID; link != "" {
		var sys computerSystem
		if sysURL, ok := p.firstMember(ctx, origin, link); ok {
			if ok2 := p.getOK(ctx, sysURL, &sys); ok2 {
				if sys.Actions.Reset != nil {
					// C2 action surface present: supported+enabled, reachable proven by this fetch
					info.Capabilities[oob.CapabilityPower] = oob.State{Supported: true, Enabled: true, Reachable: true}
				}
				if sys.Bios.OdataID != "" {
					// the BIOS configuration surface being exposed counts as enabled; reachable is judged by whether the resource was fetched
					var bios struct{}
					info.Capabilities[oob.CapabilityBIOS] = oob.State{
						Supported: true, Enabled: true, Reachable: p.getOK(ctx, p.abs(origin, sys.Bios.OdataID), &bios),
					}
				}
				if sys.Boot != nil {
					info.Capabilities[oob.CapabilityBoot] = oob.State{Supported: true, Enabled: true, Reachable: true}
				}
			}
		}
	}

	// Managers → BMC inventory (C6): the inventory evidence surface; reachable is judged by whether the member resource was fetched
	if link := root.Managers.OdataID; link != "" {
		var mgr manager
		if mgrURL, ok := p.firstMember(ctx, origin, link); ok && p.getOK(ctx, mgrURL, &mgr) {
			info.Capabilities[oob.CapabilityInventory] = oob.State{Supported: true, Enabled: true, Reachable: true}
		} else {
			info.Capabilities[oob.CapabilityInventory] = oob.State{Supported: true, Enabled: true}
		}
	}

	// console/recovery is the OEM surface (bmc-capabilities C7/C8); the standard probe does not guess without evidence.
	return info, nil
}

// getJSON GETs one Redfish resource and decodes it into into. status==0 means the transport layer failed;
// non-2xx returns the status code and an error; 2xx with an invalid JSON body returns the status code and a decode error.
func (p *Provider) getJSON(ctx context.Context, url string, into any) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
		return resp.StatusCode, fmt.Errorf("invalid JSON body: %w", err)
	}
	return resp.StatusCode, nil
}

// getOK fetches a resource and only answers whether it was fetched successfully (used for sub-resource degradation decisions, error details discarded).
func (p *Provider) getOK(ctx context.Context, url string, into any) bool {
	code, err := p.getJSON(ctx, url, into)
	return err == nil && code >= 200 && code < 300
}

// firstMember parses the collection and returns the absolute URL of its first member; a missing/empty/unfetchable
// collection all return ok=false (the corresponding capability is degraded, no error raised).
func (p *Provider) firstMember(ctx context.Context, origin, collectionLink string) (string, bool) {
	var col collection
	if !p.getOK(ctx, p.abs(origin, collectionLink), &col) {
		return "", false
	}
	if len(col.Members) == 0 {
		return "", false // the collection is valid but empty — likewise do not guess the capability
	}
	return p.abs(origin, col.Members[0].OdataID), true
}

// abs joins the resource's @odata.id (root-absolute path, e.g. /redfish/v1/Systems) into a full URL.
func (p *Provider) abs(origin, id string) string {
	if strings.Contains(id, "://") {
		return id
	}
	return origin + "/" + strings.TrimLeft(id, "/")
}
