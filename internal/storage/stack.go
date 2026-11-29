package storage

import (
	"gorm.io/gorm/clause"
)

// ============ Stack operations ============
//
// The Stack table is an index cache of Compose Stacks, upserted when agents report.

// UpsertStack inserts or updates a stack cache entry by (agent_id, name).
func (d *DB) UpsertStack(stack *Stack) error {
	return d.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "agent_id"}, {Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"running", "total", "last_action", "last_status", "last_deployed_at", "updated_at"}),
	}).Create(stack).Error
}

// ListStacks returns all stack cache entries.
func (d *DB) ListStacks() ([]*Stack, error) {
	var stacks []*Stack
	err := d.db.Order("agent_id, name").Find(&stacks).Error
	return stacks, err
}

// ListStacksByAgent returns the stack cache of a single agent.
func (d *DB) ListStacksByAgent(agentID string) ([]*Stack, error) {
	var stacks []*Stack
	err := d.db.Where("agent_id = ?", agentID).Order("name").Find(&stacks).Error
	return stacks, err
}

// DeleteStacksByAgent removes all stack cache entries of an agent (called when the agent is removed).
func (d *DB) DeleteStacksByAgent(agentID string) error {
	return d.db.Where("agent_id = ?", agentID).Delete(&Stack{}).Error
}

// ============ StackDeployment deployment history ============

// CreateStackDeployment inserts a running deployment record.
func (d *DB) CreateStackDeployment(rec *StackDeployment) error {
	return d.db.Create(rec).Error
}

// FinishStackDeployment backfills the terminal status and finish time by task ID.
func (d *DB) FinishStackDeployment(taskID, status string, finishedAt int64) error {
	return d.db.Model(&StackDeployment{}).Where("task_id = ?", taskID).
		Updates(map[string]interface{}{"status": status, "finished_at": finishedAt}).Error
}

// ListStackDeployments returns deployment history by (agent, stack) in reverse order.
func (d *DB) ListStackDeployments(agentID, stackName string, limit int) ([]*StackDeployment, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var list []*StackDeployment
	err := d.db.Where("agent_id = ? AND stack_name = ?", agentID, stackName).
		Order("id DESC").Limit(limit).Find(&list).Error
	return list, err
}

// DeleteStackDeploymentsByAgent removes all deployment history of an agent.
func (d *DB) DeleteStackDeploymentsByAgent(agentID string) error {
	return d.db.Where("agent_id = ?", agentID).Delete(&StackDeployment{}).Error
}
