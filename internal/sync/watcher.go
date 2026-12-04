package sync

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/cuihairu/cockpit/internal/inventory"
	"github.com/cuihairu/cockpit/internal/storage"
	"github.com/fsnotify/fsnotify"
)

// Watcher watches inventory file for changes
type Watcher struct {
	mu            sync.RWMutex
	inventoryPath string
	db            *storage.DB
	watcher       *fsnotify.Watcher
	ctx           context.Context
	cancel        context.CancelFunc
	lastModTime   time.Time
	onReload      func(*inventory.Inventory) error
	strict        bool
}

// Config watcher configuration
type Config struct {
	InventoryPath string
	DB            *storage.DB
	OnReload      func(*inventory.Inventory) error
	Strict        bool
}

// NewWatcher creates file watcher
func NewWatcher(cfg Config) (*Watcher, error) {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())

	return &Watcher{
		inventoryPath: cfg.InventoryPath,
		db:            cfg.DB,
		watcher:       watcher,
		ctx:           ctx,
		cancel:        cancel,
		onReload:      cfg.OnReload,
		strict:        cfg.Strict,
	}, nil
}

// Start starts watching
func (w *Watcher) Start() error {
	// Add watch to directory
	dir := filepath.Dir(w.inventoryPath)
	if err := w.watcher.Add(dir); err != nil {
		w.Stop()
		return err
	}

	// Initial load
	if err := w.loadInventory(); err != nil {
		if w.strict {
			w.Stop()
			return err
		}
		log.Printf("Initial load failed: %v", err)
	}

	// Start watch loop
	go w.watchLoop()

	log.Printf("Started watching inventory file: %s", w.inventoryPath)
	return nil
}

// Stop stops watching
func (w *Watcher) Stop() {
	w.cancel()
	if w.watcher != nil {
		w.watcher.Close()
	}
	log.Println("Stopped inventory watcher")
}

// watchLoop watches for file changes
func (w *Watcher) watchLoop() {
	// Stop NewTimer(0)'s initial fire immediately, so the first select round does not receive one extra tick.
	// (Since go1.23, Stop guarantees no old value is delivered afterwards, so there is no need to drain the channel.)
	debounceTimer := time.NewTimer(0)
	debounceTimer.Stop()

	for {
		select {
		case <-w.ctx.Done():
			return

		case event, ok := <-w.watcher.Events:
			if !ok {
				return
			}

			if filepath.Clean(event.Name) != filepath.Clean(w.inventoryPath) {
				continue
			}

			if event.Has(fsnotify.Write) || event.Has(fsnotify.Create) {
				log.Printf("Inventory file modified: %s", event.Name)
				debounceTimer.Reset(500 * time.Millisecond)
			}

		case _, ok := <-w.watcher.Errors:
			if !ok {
				return
			}

		case <-debounceTimer.C:
			w.loadInventory()
		}
	}
}

// loadInventory loads and applies inventory
func (w *Watcher) loadInventory() error {
	info, err := os.Stat(w.inventoryPath)
	if err != nil {
		return err
	}

	w.mu.RLock()
	if !info.ModTime().After(w.lastModTime) {
		w.mu.RUnlock()
		return nil
	}
	w.mu.RUnlock()

	// Read file
	data, err := os.ReadFile(w.inventoryPath)
	if err != nil {
		return err
	}

	// Parse inventory
	inv, err := inventory.Parse(data)
	if err != nil {
		return err
	}

	// Apply to database (no failure path; see the applyInventory comment)
	w.applyInventory(inv)

	// Call custom reload handler
	if w.onReload != nil {
		if err := w.onReload(inv); err != nil {
			log.Printf("Reload handler error: %v", err)
		}
	}

	w.mu.Lock()
	w.lastModTime = info.ModTime()
	w.mu.Unlock()

	regionCount := len(inv.Regions)
	agentCount := countAgents(inv)
	log.Printf("Inventory loaded: %d regions, %d agents", regionCount, agentCount)

	return nil
}

// applyInventory applies inventory to database via the shared Syncer.
// Reuse inventory.Syncer to unify the sync logic, avoiding two parallel implementations for CLI sync and watch.
// Inside Syncer, a single-record persistence failure is only counted and not rethrown, so there is no failure path here.
func (w *Watcher) applyInventory(inv *inventory.Inventory) {
	if w.db == nil || inv == nil {
		return
	}

	result := inventory.NewSyncer(w.db).Sync(w.ctx, inv)

	log.Printf("Inventory applied: agents=%d domains=%d certificates=%d compute=%d services=%d gateways=%d storages=%d",
		countResult(result.Agents),
		countResult(result.Domains),
		countResult(result.Certificates),
		countResult(result.ComputeInstances),
		countResult(result.Services),
		countResult(result.Gateways),
		countResult(result.Storages))
}

// countResult sums up the total number of ResourceResult items processed (Created+Updated+Errors)
func countResult(r *inventory.ResourceResult) int {
	if r == nil {
		return 0
	}
	return r.Created + r.Updated + r.Errors
}

// ForceReload forces a reload of inventory
func (w *Watcher) ForceReload() error {
	return w.loadInventory()
}

// GetInventory gets current inventory
func (w *Watcher) GetInventory() (*inventory.Inventory, error) {
	data, err := os.ReadFile(w.inventoryPath)
	if err != nil {
		return nil, err
	}

	return inventory.Parse(data)
}

// GetLastModTime returns last modification time
func (w *Watcher) GetLastModTime() time.Time {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.lastModTime
}

// countAgents counts agents in inventory
func countAgents(inv *inventory.Inventory) int {
	count := 0
	for _, region := range inv.Regions {
		for _, zone := range region.Zones {
			count += len(zone.Agents)
		}
	}
	return count
}

// Manager manages inventory sync
type Manager struct {
	watcher *Watcher
	db      *storage.DB
}

// NewManager creates sync manager
func NewManager(inventoryPath string, db *storage.DB) (*Manager, error) {
	return NewManagerWithConfig(Config{
		InventoryPath: inventoryPath,
		DB:            db,
	})
}

// NewManagerWithConfig creates sync manager with full watcher configuration.
func NewManagerWithConfig(cfg Config) (*Manager, error) {
	watcher, err := NewWatcher(cfg)
	if err != nil {
		return nil, err
	}

	return &Manager{
		watcher: watcher,
		db:      cfg.DB,
	}, nil
}

// Start starts the manager
func (m *Manager) Start() error {
	return m.watcher.Start()
}

// Stop stops the manager
func (m *Manager) Stop() {
	m.watcher.Stop()
}

// Reload reloads inventory
func (m *Manager) Reload() error {
	return m.watcher.ForceReload()
}

// Consistency compares what the inventory declares against what the database actually reports (drift-design.md M6 D28)
func (m *Manager) Consistency() (*inventory.ConsistencyReport, error) {
	inv, err := m.watcher.GetInventory()
	if err != nil {
		return nil, err
	}
	agents, err := m.db.ListAgents()
	if err != nil {
		return nil, err
	}
	return inventory.CompareAgents(inv, agents), nil
}

// Validate validates inventory file
func (m *Manager) Validate() error {
	_, err := m.watcher.GetInventory()
	return err
}
