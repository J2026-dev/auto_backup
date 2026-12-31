package policy

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

const revocationFile = "policy.revoked.json"

// Keep only the ordering fence, never the old policy or credentials.
type revocation struct {
	AgentID  string `json:"agent_id"`
	PolicyID string `json:"policy_id"`
	Revision int64  `json:"revision"`
}

// LoadPolicyState is for reconciliation only. Task callers use LoadPolicy,
// which reports a revoked policy as absent. The marker wins even if a crash
// left policy.json behind. A newer policy supersedes it without a delete gap.
func (s *Store) LoadPolicyState() (*protocol.PolicyPushPayload, error) {
	active, err := s.readPolicy()
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	data, markerErr := os.ReadFile(s.path(revocationFile))
	if os.IsNotExist(markerErr) {
		return active, err
	}
	if markerErr != nil {
		return nil, markerErr
	}
	var m revocation
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}
	if m.AgentID == "" || m.PolicyID == "" || m.Revision <= 0 {
		return nil, errors.New("invalid policy revocation marker")
	}
	if active != nil && (active.Revision > m.Revision || (active.AgentID != "" && active.AgentID != m.AgentID)) {
		return active, nil
	}
	return &protocol.PolicyPushPayload{AgentID: m.AgentID, PolicyID: m.PolicyID, Revision: m.Revision, Revoked: true}, nil
}

// RevokePolicy is called under the handler's configuration lock. Persist the
// fence before unlinking the old policy so retries can finish interrupted cleanup.
func (s *Store) RevokePolicy(p *protocol.PolicyPushPayload) error {
	if p == nil || !p.Revoked || p.AgentID == "" || p.PolicyID == "" || p.Revision <= 0 {
		return errors.New("invalid policy revocation")
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	data, err := json.Marshal(revocation{AgentID: p.AgentID, PolicyID: p.PolicyID, Revision: p.Revision})
	if err != nil {
		return err
	}
	if err := replacePolicyFile(s.path(revocationFile), data); err != nil {
		return err
	}
	return s.DeletePolicy()
}

// A reader must never observe truncated credentials or a partial fence.
func replacePolicyFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".policy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
