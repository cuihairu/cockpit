package inventory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// Inventory infrastructure inventory
type Inventory struct {
	Version          string                      `yaml:"version"`
	Metadata         Metadata                    `yaml:"metadata,omitempty"`
	Regions          map[string]*Region          `yaml:"regions,omitempty"`
	Domains          map[string]*Domain          `yaml:"domains,omitempty"`
	Resources        map[string]*Ref             `yaml:"resources,omitempty"`
	Templates        map[string]*Template        `yaml:"templates,omitempty"`
	ComputeInstances map[string]*ComputeInstance `yaml:"computeInstances,omitempty"`
	Services         map[string]*Service         `yaml:"services,omitempty"`
	Gateways         map[string]*Gateway         `yaml:"gateways,omitempty"`
	Storages         map[string]*Storage         `yaml:"storages,omitempty"`
}

// Metadata metadata
type Metadata struct {
	Name        string            `yaml:"name,omitempty"`
	Description string            `yaml:"description,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
}

// Region geography region
type Region struct {
	ID          string            `yaml:"id"`
	Name        string            `yaml:"name,omitempty"`
	Description string            `yaml:"description,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	Zones       map[string]*Zone  `yaml:"zones,omitempty"`
}

// Zone availability zone
type Zone struct {
	ID          string            `yaml:"id"`
	Name        string            `yaml:"name,omitempty"`
	Description string            `yaml:"description,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	Endpoints   []string          `yaml:"endpoints,omitempty"` // API endpoints
	Agents      map[string]*Agent `yaml:"agents,omitempty"`
}

// Agent Agent definition
type Agent struct {
	ID           string            `yaml:"id"`
	Name         string            `yaml:"name,omitempty"`
	Hostname     string            `yaml:"hostname,omitempty"`
	IP           string            `yaml:"ip,omitempty"`
	Port         int               `yaml:"port,omitempty"`
	Labels       map[string]string `yaml:"labels,omitempty"`
	Capabilities []string          `yaml:"capabilities,omitempty"` // pve, docker, openwrt, etc
	Config       map[string]any    `yaml:"config,omitempty"`       // Agent specific config
}

// Domain domain name definition
type Domain struct {
	ID           string            `yaml:"id"`
	Domain       string            `yaml:"domain"`
	Provider     string            `yaml:"provider,omitempty"` // cloudflare, godaddy, etc
	Agent        string            `yaml:"agent,omitempty"`    // associated Agent ID
	AutoRenew    bool              `yaml:"autoRenew,omitempty"`
	Labels       map[string]string `yaml:"labels,omitempty"`
	Certificates []*Certificate    `yaml:"certificates,omitempty"`
}

// Certificate certificate definition
type Certificate struct {
	ID              string            `yaml:"id"`
	Domain          string            `yaml:"domain"`             // or a key referencing one in domains
	Provider        string            `yaml:"provider,omitempty"` // letsencrypt, zerossl, etc
	Agent           string            `yaml:"agent,omitempty"`
	AutoRenew       bool              `yaml:"autoRenew,omitempty"`
	RenewBeforeDays int               `yaml:"renewBeforeDays,omitempty"`
	Labels          map[string]string `yaml:"labels,omitempty"`
}

// Ref resource reference (use Ref to link to other resources)
type Ref struct {
	Ref string `yaml:"$ref"` // reference path, e.g. "regions.home.zone-a.servers.pve01"
}

// Template template definition
type Template struct {
	ID          string            `yaml:"id"`
	Description string            `yaml:"description,omitempty"`
	Labels      map[string]string `yaml:"labels,omitempty"`
	Spec        map[string]any    `yaml:"spec"`
}

// ComputeInstance compute resource (defined under Zone)
type ComputeInstance struct {
	ID       string            `yaml:"id"`
	Name     string            `yaml:"name"`
	Type     string            `yaml:"type"` // vm, container, baremetal
	Agent    string            `yaml:"agent"`
	Region   string            `yaml:"region,omitempty"`
	Zone     string            `yaml:"zone,omitempty"`
	Template string            `yaml:"template,omitempty"`
	CPU      int               `yaml:"cpu,omitempty"`
	Memory   int               `yaml:"memory,omitempty"` // MB
	Disk     int               `yaml:"disk,omitempty"`   // GB
	IPv4     string            `yaml:"ipv4,omitempty"`
	IPv6     string            `yaml:"ipv6,omitempty"`
	Labels   map[string]string `yaml:"labels,omitempty"`
	Tags     []string          `yaml:"tags,omitempty"`
}

// Service service definition
type Service struct {
	ID       string            `yaml:"id"`
	Name     string            `yaml:"name"`
	Type     string            `yaml:"type"` // http, tcp, database
	Agent    string            `yaml:"agent,omitempty"`
	Region   string            `yaml:"region,omitempty"`
	Zone     string            `yaml:"zone,omitempty"`
	URL      string            `yaml:"url,omitempty"`
	Endpoint *Endpoint         `yaml:"endpoint,omitempty"`
	Interval int               `yaml:"interval,omitempty"` // check interval (seconds)
	Labels   map[string]string `yaml:"labels,omitempty"`
}

// Endpoint endpoint definition
type Endpoint struct {
	Host string `yaml:"host"`
	Port int    `yaml:"port"`
	Path string `yaml:"path,omitempty"`
}

// Gateway gateway definition
type Gateway struct {
	ID       string            `yaml:"id"`
	Name     string            `yaml:"name"`
	Type     string            `yaml:"type"` // openwrt, pfsense, etc
	Agent    string            `yaml:"agent"`
	Region   string            `yaml:"region,omitempty"`
	Zone     string            `yaml:"zone,omitempty"`
	IPv4     string            `yaml:"ipv4,omitempty"`
	IPv6     string            `yaml:"ipv6,omitempty"`
	Upstream string            `yaml:"upstream,omitempty"`
	Labels   map[string]string `yaml:"labels,omitempty"`
}

// Storage storage definition
type Storage struct {
	ID     string            `yaml:"id"`
	Name   string            `yaml:"name"`
	Type   string            `yaml:"type"` // nfs, iscsi, local, ceph
	Agent  string            `yaml:"agent,omitempty"`
	Region string            `yaml:"region,omitempty"`
	Zone   string            `yaml:"zone,omitempty"`
	Path   string            `yaml:"path,omitempty"`
	Labels map[string]string `yaml:"labels,omitempty"`
}

// ParseFile parses an inventory file
func ParseFile(path string) (*Inventory, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	return Parse(data)
}

// Parse parses inventory YAML
func Parse(data []byte) (*Inventory, error) {
	var inv Inventory
	if err := yaml.Unmarshal(data, &inv); err != nil {
		return nil, fmt.Errorf("unmarshal yaml: %w", err)
	}

	// validate
	if err := inv.Validate(); err != nil {
		return nil, fmt.Errorf("validate: %w", err)
	}

	return &inv, nil
}

// Validate validates the inventory configuration
func (i *Inventory) Validate() error {
	// check the version
	if i.Version == "" {
		return fmt.Errorf("version is required")
	}
	if !strings.HasPrefix(i.Version, "v1") {
		return fmt.Errorf("unsupported version: %s", i.Version)
	}

	// validate domains
	for id, domain := range i.Domains {
		if domain == nil {
			continue
		}
		domain.ID = id
		if domain.Domain == "" {
			return fmt.Errorf("domain %s: domain name is required", id)
		}
	}

	// validate regions
	for regionID, region := range i.Regions {
		if region == nil {
			continue
		}
		region.ID = regionID

		// validate zones
		for zoneID, zone := range region.Zones {
			if zone == nil {
				continue
			}
			zone.ID = zoneID

			// validate Agents
			for agentID, agent := range zone.Agents {
				if agent == nil {
					continue
				}
				agent.ID = agentID
				if agent.Hostname == "" && agent.IP == "" {
					return fmt.Errorf("region %s zone %s agent %s: hostname or ip required", regionID, zoneID, agentID)
				}
			}
		}
	}

	return nil
}

// ResolveRef resolves a reference path
// Supported path formats:
// - "regions.<region>.zones.<zone>.agents.<agent>"
// - "domains.<domain>"
func (i *Inventory) ResolveRef(refPath string) (any, error) {
	parts := strings.Split(refPath, ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid ref path: %s", refPath)
	}

	switch parts[0] {
	case "regions":
		return i.resolveRegionRef(parts[1:])
	case "domains":
		if domain, ok := i.Domains[parts[1]]; ok {
			return domain, nil
		}
		return nil, fmt.Errorf("domain not found: %s", parts[1])
	default:
		return nil, fmt.Errorf("unsupported ref type: %s", parts[0])
	}
}

func (i *Inventory) resolveRegionRef(parts []string) (any, error) {
	if len(parts) < 2 {
		return nil, fmt.Errorf("invalid region ref")
	}

	region, ok := i.Regions[parts[0]]
	if !ok {
		return nil, fmt.Errorf("region not found: %s", parts[0])
	}

	if parts[1] == "zones" {
		if len(parts) < 3 {
			return nil, fmt.Errorf("invalid zone ref")
		}
		zone, ok := region.Zones[parts[2]]
		if !ok {
			return nil, fmt.Errorf("zone not found: %s", parts[2])
		}

		if len(parts) > 3 && parts[3] == "agents" {
			if len(parts) < 5 {
				return nil, fmt.Errorf("invalid agent ref")
			}
			agent, ok := zone.Agents[parts[4]]
			if !ok {
				return nil, fmt.Errorf("agent not found: %s", parts[4])
			}
			return agent, nil
		}
		return zone, nil
	}

	return region, nil
}

// GetAgents gets all Agents
func (i *Inventory) GetAgents() map[string]*AgentLocation {
	agents := make(map[string]*AgentLocation)

	for regionID, region := range i.Regions {
		for zoneID, zone := range region.Zones {
			for agentID, agent := range zone.Agents {
				if agent == nil {
					continue
				}
				agents[agentID] = &AgentLocation{
					Agent:      agent,
					Region:     regionID,
					Zone:       zoneID,
					RegionName: region.Name,
					ZoneName:   zone.Name,
				}
			}
		}
	}

	return agents
}

// AgentLocation Agent with location information
type AgentLocation struct {
	*Agent
	Region     string
	Zone       string
	RegionName string
	ZoneName   string
}

// GetDomains gets all domains
func (i *Inventory) GetDomains() []*Domain {
	domains := make([]*Domain, 0, len(i.Domains))
	for _, domain := range i.Domains {
		if domain != nil {
			domains = append(domains, domain)
		}
	}
	return domains
}

// GetCertificates gets all certificates
func (i *Inventory) GetCertificates() []*Certificate {
	certs := make([]*Certificate, 0)
	for _, domain := range i.Domains {
		if domain == nil {
			continue
		}
		for _, cert := range domain.Certificates {
			if cert != nil {
				certs = append(certs, cert)
			}
		}
	}
	return certs
}

// GetComputeInstances gets all compute instances
func (i *Inventory) GetComputeInstances() []*ComputeInstance {
	instances := make([]*ComputeInstance, 0, len(i.ComputeInstances))
	for _, inst := range i.ComputeInstances {
		if inst != nil {
			instances = append(instances, inst)
		}
	}
	return instances
}

// GetServices gets all services
func (i *Inventory) GetServices() []*Service {
	services := make([]*Service, 0, len(i.Services))
	for _, svc := range i.Services {
		if svc != nil {
			services = append(services, svc)
		}
	}
	return services
}

// GetGateways gets all gateways
func (i *Inventory) GetGateways() []*Gateway {
	gateways := make([]*Gateway, 0, len(i.Gateways))
	for _, gw := range i.Gateways {
		if gw != nil {
			gateways = append(gateways, gw)
		}
	}
	return gateways
}

// GetStorages gets all storages
func (i *Inventory) GetStorages() []*Storage {
	storages := make([]*Storage, 0, len(i.Storages))
	for _, st := range i.Storages {
		if st != nil {
			storages = append(storages, st)
		}
	}
	return storages
}

// Write writes the inventory to a file
func (i *Inventory) Write(path string) error {
	// make sure the directory exists
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}

	data, err := yaml.Marshal(i)
	if err != nil {
		return fmt.Errorf("marshal yaml: %w", err)
	}

	return os.WriteFile(path, data, 0644)
}

// Merge merges another inventory
func (i *Inventory) Merge(other *Inventory) {
	if other == nil {
		return
	}
	if other.Regions != nil {
		if i.Regions == nil {
			i.Regions = make(map[string]*Region)
		}
		for k, v := range other.Regions {
			i.Regions[k] = v
		}
	}
	if other.Domains != nil {
		if i.Domains == nil {
			i.Domains = make(map[string]*Domain)
		}
		for k, v := range other.Domains {
			i.Domains[k] = v
		}
	}
	if other.Resources != nil {
		if i.Resources == nil {
			i.Resources = make(map[string]*Ref)
		}
		for k, v := range other.Resources {
			i.Resources[k] = v
		}
	}
}

// LoadDir loads all inventory files in a directory
func LoadDir(dir string) (*Inventory, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read directory: %w", err)
	}

	merged := &Inventory{Version: "v1"}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".yaml") && !strings.HasSuffix(entry.Name(), ".yml") {
			continue
		}

		path := filepath.Join(dir, entry.Name())
		inv, err := ParseFile(path)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", entry.Name(), err)
		}

		merged.Merge(inv)
	}

	return merged, nil
}
