package db

import (
	"errors"

	"gorm.io/gorm"
)

// PolicyDelivery outlives the policy row and individual command deadlines.
// It contains no credentials. A missing row is NOT a request to revoke.
type PolicyDelivery struct {
	AgentID         string `gorm:"type:text;primaryKey"`
	Revision        int64
	DeletedPolicyID string
	RevokeMessageID string
}

// AdvancePolicyDelivery runs in the caller's immediate SQLite transaction,
// serialized with policy mutations and command creation. Never reuse a
// revision, even when the same agent gets a completely new policy.
func AdvancePolicyDelivery(tx *gorm.DB, agentID, deletedPolicyID string) (PolicyDelivery, error) {
	var state PolicyDelivery
	err := tx.First(&state, "agent_id = ?", agentID).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return state, err
	}
	state.AgentID = agentID
	state.Revision++
	state.DeletedPolicyID = deletedPolicyID
	state.RevokeMessageID = ""
	err = tx.Save(&state).Error
	return state, err
}
