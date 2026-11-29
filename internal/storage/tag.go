package storage

import (
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Server tags (2026-10-02): a server-side persisted, cross-device consistent classification dimension.
//
// Difference from Agent.Labels (agent self-reported key-value, e.g. env=prod): tags are
// classifications applied by a human in the console (nameable/recolorable/deletable), unrelated to the agent implementation; the former is
// overwritten on registration, while the latter is independent of the agent lifecycle (deleting a tag does not delete the server).
//
// The association uses an explicit join table AgentTagAssignment instead of GORM many2many: both the read and write sides
// need reverse lookup from tag to agent (tag counts in lists, filtering machines by tag), which the explicit table supports directly.
type AgentTag struct {
	ID        string    `gorm:"primaryKey" json:"id"`
	Name      string    `gorm:"uniqueIndex;size:64;not null" json:"name"`
	Color     string    `gorm:"size:32" json:"color"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// AgentTagAssignment association row between a tag and a server (composite primary key = at most one row per tag per machine)
type AgentTagAssignment struct {
	AgentID string `gorm:"primaryKey" json:"agentId"`
	TagID   string `gorm:"primaryKey;index" json:"tagId"`
	// TaggedAt the moment the tag was applied
	TaggedAt time.Time `json:"taggedAt"`
}

// ErrTagNotFound tag does not exist
var ErrTagNotFound = errors.New("tag not found")

// ErrTagNameTaken tag name already taken (Name unique index)
var ErrTagNameTaken = errors.New("tag name already exists")

// newTagID generates a tag ID (16 bytes hex). Reuses the randRead injection point from remote_credential.go.
func newTagID() (string, error) {
	b := make([]byte, 16)
	if _, err := randRead(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// NormalizeTagName normalizes a tag name: trims surrounding whitespace and clamps to 64 characters (matching the column width).
func NormalizeTagName(name string) string {
	name = strings.TrimSpace(name)
	if len(name) > 64 {
		name = strings.TrimSpace(name[:64])
	}
	return name
}

// CreateTag creates a new tag. A duplicate name returns ErrTagNameTaken (for the handler to map to 409).
func (d *DB) CreateTag(name, color string) (*AgentTag, error) {
	name = NormalizeTagName(name)
	if name == "" {
		return nil, errors.New("tag name is required")
	}

	// Check for duplicates first to give a recognizable error; under concurrency the unique index may still be hit, callers fall back to matching the error text
	var existing AgentTag
	if err := d.db.First(&existing, "name = ?", name).Error; err == nil {
		return nil, ErrTagNameTaken
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	id, err := newTagID()
	if err != nil {
		return nil, err
	}

	tag := &AgentTag{ID: id, Name: name, Color: strings.TrimSpace(color)}
	if err := d.db.Create(tag).Error; err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, ErrTagNameTaken
		}
		return nil, err
	}
	return tag, nil
}

// UpdateTag renames and/or recolors. Both are optional (empty string means no change).
func (d *DB) UpdateTag(id, name, color string) error {
	tag, err := d.GetTag(id)
	if err != nil {
		return err
	}

	if n := NormalizeTagName(name); n != "" && n != tag.Name {
		var clash AgentTag
		if err := d.db.First(&clash, "name = ? AND id <> ?", n, id).Error; err == nil {
			return ErrTagNameTaken
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		tag.Name = n
	}
	if c := strings.TrimSpace(color); c != "" {
		tag.Color = c
	}

	return d.db.Save(tag).Error
}

// GetTag gets a single tag
func (d *DB) GetTag(id string) (*AgentTag, error) {
	var tag AgentTag
	err := d.db.First(&tag, "id = ?", id).Error
	if err == gorm.ErrRecordNotFound {
		return nil, ErrTagNotFound
	}
	return &tag, err
}

// DeleteTag deletes a tag and its association rows. Servers themselves are unaffected (only associations are removed).
func (d *DB) DeleteTag(id string) error {
	if _, err := d.GetTag(id); err != nil {
		return err
	}
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tag_id = ?", id).Delete(&AgentTagAssignment{}).Error; err != nil {
			return err
		}
		return tx.Delete(&AgentTag{}, "id = ?", id).Error
	})
}

// ListTags lists tags (by creation time), along with the number of servers each tag is attached to.
func (d *DB) ListTags() ([]*AgentTag, error) {
	var tags []*AgentTag
	if err := d.db.Order("created_at").Find(&tags).Error; err != nil {
		return nil, err
	}
	return tags, nil
}

// TagCounts maps tag → number of attached servers
func (d *DB) TagCounts() (map[string]int, error) {
	type row struct {
		TagID string
		N     int
	}
	var rows []row
	if err := d.db.Model(&AgentTagAssignment{}).
		Select("tag_id, count(*) as n").
		Group("tag_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(rows))
	for _, r := range rows {
		counts[r.TagID] = r.N
	}
	return counts, nil
}

// AgentTagCounts counts tags per agent (AgentID → tag count)
func (d *DB) AgentTagCounts(agentIDs []string) (map[string]int, error) {
	if len(agentIDs) == 0 {
		return map[string]int{}, nil
	}
	type row struct {
		AgentID string
		N       int
	}
	var rows []row
	if err := d.db.Model(&AgentTagAssignment{}).
		Select("agent_id, count(*) as n").
		Where("agent_id IN ?", agentIDs).
		Group("agent_id").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	counts := make(map[string]int, len(rows))
	for _, r := range rows {
		counts[r.AgentID] = r.N
	}
	return counts, nil
}

// AgentTags gets the tags of a single server
func (d *DB) AgentTags(agentID string) ([]*AgentTag, error) {
	var tags []*AgentTag
	err := d.db.Model(&AgentTag{}).
		Joins("JOIN agent_tag_assignments a ON a.tag_id = agent_tags.id").
		Where("a.agent_id = ?", agentID).
		Order("agent_tags.name").
		Find(&tags).Error
	return tags, err
}

// TagsForAgents batch-loads the tags of multiple servers (agentID → tag list).
// The agent list endpoint uses it to avoid N+1 queries.
func (d *DB) TagsForAgents(agentIDs []string) (map[string][]*AgentTag, error) {
	result := make(map[string][]*AgentTag, len(agentIDs))
	if len(agentIDs) == 0 {
		return result, nil
	}

	type row struct {
		AgentID string
		ID      string
		Name    string
		Color   string
	}
	var rows []row
	err := d.db.Model(&AgentTagAssignment{}).
		Select("agent_tag_assignments.agent_id AS agent_id, agent_tags.id AS id, agent_tags.name AS name, agent_tags.color AS color").
		Joins("JOIN agent_tags ON agent_tags.id = agent_tag_assignments.tag_id").
		Where("agent_tag_assignments.agent_id IN ?", agentIDs).
		Order("agent_tags.name").
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		result[r.AgentID] = append(result[r.AgentID], &AgentTag{ID: r.ID, Name: r.Name, Color: r.Color})
	}
	return result, nil
}

// AgentIDsByTag gets server IDs by tag (storage-side support for tag filtering)
func (d *DB) AgentIDsByTag(tagID string) ([]string, error) {
	var ids []string
	err := d.db.Model(&AgentTagAssignment{}).
		Where("tag_id = ?", tagID).
		Pluck("agent_id", &ids).Error
	return ids, err
}

// SetAgentTags overwrites the tag set of a single server (idempotent: repeated calls with the same set have no side effects).
// A nonexistent tagID returns ErrTagNotFound, avoiding silently writing dangling associations.
func (d *DB) SetAgentTags(agentID string, tagIDs []string) error {
	if _, err := d.GetAgent(agentID); err != nil {
		return err
	}

	seen := make(map[string]bool, len(tagIDs))
	unique := make([]string, 0, len(tagIDs))
	for _, id := range tagIDs {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		unique = append(unique, id)
	}

	if len(unique) > 0 {
		var found int64
		if err := d.db.Model(&AgentTag{}).Where("id IN ?", unique).Count(&found).Error; err != nil {
			return err
		}
		if int(found) != len(unique) {
			return ErrTagNotFound
		}
	}

	now := time.Now()
	return d.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("agent_id = ?", agentID).Delete(&AgentTagAssignment{}).Error; err != nil {
			return err
		}
		if len(unique) == 0 {
			return nil
		}
		rows := make([]AgentTagAssignment, 0, len(unique))
		for _, id := range unique {
			rows = append(rows, AgentTagAssignment{AgentID: agentID, TagID: id, TaggedAt: now})
		}
		return tx.Create(&rows).Error
	})
}

// ClearAgentTags removes all tags from a server (called when an agent is deleted,
// to avoid tag rows being left dangling when the server disappears)
func (d *DB) ClearAgentTags(agentID string) error {
	return d.db.Where("agent_id = ?", agentID).Delete(&AgentTagAssignment{}).Error
}
