package policy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/J2026-dev/auto_backup/pkg/protocol"
)

func TestRevocationFenceWinsOverLeftoverFileButNotNewPolicy(t *testing.T) {
	dir := t.TempDir()
	s := NewStore(dir)
	old := &protocol.PolicyPushPayload{AgentID: "node", PolicyID: "A", Revision: 1, ResticPassword: "old-secret"}
	require.NoError(t, s.SavePolicy(old))
	marker := &protocol.PolicyPushPayload{AgentID: "node", PolicyID: "A", Revision: 2, Revoked: true, ResticPassword: "never-persist"}
	require.NoError(t, s.RevokePolicy(marker))
	require.NoFileExists(t, filepath.Join(dir, PolicyFileName))
	raw, err := os.ReadFile(filepath.Join(dir, revocationFile))
	require.NoError(t, err)
	require.JSONEq(t, `{"agent_id":"node","policy_id":"A","revision":2}`, string(raw))
	// Simulate interruption between marker commit and unlink.
	require.NoError(t, s.SavePolicy(old))
	s = NewStore(dir)
	_, err = s.LoadPolicy()
	require.ErrorIs(t, err, os.ErrNotExist)
	state, err := s.LoadPolicyState()
	require.NoError(t, err)
	require.True(t, state.Revoked)
	require.Equal(t, int64(2), state.Revision)
	newer := &protocol.PolicyPushPayload{AgentID: "node", PolicyID: "B", Revision: 3}
	require.NoError(t, s.SavePolicy(newer))
	active, err := NewStore(dir).LoadPolicy()
	require.NoError(t, err)
	require.Equal(t, newer, active)
}

func TestLegacyRevocationPlaceholderNeverBecomesRunnable(t *testing.T) {
	s := NewStore(t.TempDir())
	// Simulate the pre-revision agent saving only the fields it knew.
	require.NoError(t, s.SavePolicy(&protocol.PolicyPushPayload{
		AgentID: "node", PlainBackup: true, Storage: protocol.StorageConfig{RcloneType: protocol.RevokedRcloneType},
	}))
	_, err := s.LoadPolicy()
	require.ErrorIs(t, err, os.ErrNotExist)
}
