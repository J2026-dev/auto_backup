package protocol

// ValidForAgent checks the terminal report shape. The connection is the
// authority; legacy senders may omit agent_id, but cannot choose another one.
// Command ownership and restore target matching are enforced by the Master.
func (r TaskResultPayload) ValidForAgent(agentID string) bool {
	if agentID == "" || (r.AgentID != "" && r.AgentID != agentID) {
		return false
	}
	switch r.Status {
	case "success", "failed", "cancelled", "timeout":
	default:
		return false
	}
	switch r.TaskType {
	case "backup":
		return true
	case "restore", "maintenance":
		return len(r.Snapshots) == 0
	default:
		return false
	}
}
