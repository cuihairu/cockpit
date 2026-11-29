package storage

import (
	"time"
)

// Proxy is a proxy configuration.
type Proxy struct {
	ID          string    `gorm:"primaryKey" json:"id"`
	Name        string    `gorm:"size:100;not null" json:"name"`
	AgentID     string    `gorm:"size:100;index;not null" json:"agentId"`
	ProxyType   string    `gorm:"size:10;not null" json:"proxyType"` // tcp (udp not implemented; rejected by the API, see D-2026-10-08-2)
	RemotePort  int       `gorm:"not null" json:"remotePort"`        // Port the Server listens on
	Target      string    `gorm:"size:255;not null" json:"target"`   // Target address, e.g. 192.168.31.1:80
	Description string    `gorm:"size:500" json:"description"`
	Enabled     bool      `gorm:"default:true" json:"enabled"`
	CreatedBy   string    `gorm:"size:100" json:"createdBy"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// TableName specifies the table name.
func (Proxy) TableName() string {
	return "proxies"
}

// CreateProxy creates a proxy configuration.
func (d *DB) CreateProxy(proxy *Proxy) error {
	return d.db.Create(proxy).Error
}

// GetProxy returns a single proxy configuration.
func (d *DB) GetProxy(id string) (*Proxy, error) {
	var proxy Proxy
	err := d.db.First(&proxy, "id = ?", id).Error
	if err == nil {
		return &proxy, nil
	}
	return nil, err
}

// ListProxies returns the list of proxy configurations.
func (d *DB) ListProxies(agentID string) ([]*Proxy, error) {
	var proxies []*Proxy
	query := d.db.Order("created_at DESC")
	if agentID != "" {
		query = query.Where("agent_id = ?", agentID)
	}
	err := query.Find(&proxies).Error
	return proxies, err
}

// ListEnabledProxies returns the enabled proxy configurations.
func (d *DB) ListEnabledProxies() ([]*Proxy, error) {
	var proxies []*Proxy
	err := d.db.Where("enabled = ?", true).Find(&proxies).Error
	return proxies, err
}

// UpdateProxy updates a proxy configuration.
func (d *DB) UpdateProxy(proxy *Proxy) error {
	return d.db.Save(proxy).Error
}

// DeleteProxy deletes a proxy configuration.
func (d *DB) DeleteProxy(id string) error {
	return d.db.Delete(&Proxy{}, "id = ?", id).Error
}

// GetProxyByRemotePort returns the proxy configuration matching a remote port.
func (d *DB) GetProxyByRemotePort(port int) (*Proxy, error) {
	var proxy Proxy
	err := d.db.Where("remote_port = ? AND enabled = ?", port, true).First(&proxy).Error
	if err == nil {
		return &proxy, nil
	}
	return nil, err
}
