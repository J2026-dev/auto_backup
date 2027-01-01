package db

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAgentTokenMigrationOnReopen(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "vaultfleet.db")
	old, err := sql.Open("sqlite", file)
	require.NoError(t, err)
	_, err = old.Exec(`CREATE TABLE agents (
        id text PRIMARY KEY, name text NOT NULL, enroll_token text, agent_token text,
        status text DEFAULT 'offline', last_seen_at datetime, system_info text,
        created_at datetime, updated_at datetime
    );
    CREATE UNIQUE INDEX idx_agents_enroll_token_nonempty ON agents(enroll_token) WHERE enroll_token <> '';
    CREATE UNIQUE INDEX idx_agents_agent_token_nonempty ON agents(agent_token) WHERE agent_token <> '';`)
	require.NoError(t, err)
	const enroll = "ek_legacy_pending_secret"
	const active = "ak_legacy_connected_secret"
	_, err = old.Exec(`INSERT INTO agents(id,name,enroll_token,agent_token) VALUES
        ('1','active','',?),('2','pending',?,NULL),('3','migrated','',?),('4','empty',NULL,'')`, active, enroll, TokenDigest("previous"))
	require.NoError(t, err)
	require.NoError(t, old.Close())
	require.NoError(t, os.Chmod(dir, 0755))
	require.NoError(t, os.Chmod(file, 0644))

	for range 2 {
		database, err := New(dir)
		require.NoError(t, err)
		pool, err := database.DB.DB()
		require.NoError(t, err)
		var nodes []Agent
		require.NoError(t, database.DB.Order("id").Find(&nodes).Error)
		require.Len(t, nodes, 4)
		require.Equal(t, TokenDigest(active), nodes[0].AgentToken)
		require.Equal(t, TokenDigest(enroll), nodes[1].EnrollToken)
		require.Empty(t, nodes[1].AgentToken)
		require.Equal(t, TokenDigest("previous"), nodes[2].AgentToken)
		require.Empty(t, nodes[3].EnrollToken)
		require.True(t, nodes[0].UpdatedAt.IsZero())
		for _, suffix := range []string{"", "-wal", "-shm"} {
			data, err := os.ReadFile(file + suffix)
			if suffix != "" && os.IsNotExist(err) {
				continue
			}
			require.NoError(t, err)
			require.False(t, bytes.Contains(data, []byte(active)))
			require.False(t, bytes.Contains(data, []byte(enroll)))
			if runtime.GOOS != "windows" {
				info, err := os.Stat(file + suffix)
				require.NoError(t, err)
				require.Equal(t, os.FileMode(0600), info.Mode().Perm())
			}
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(dir)
			require.NoError(t, err)
			require.Equal(t, os.FileMode(0700), info.Mode().Perm())
		}
		require.NoError(t, pool.Close())
	}
}

func TestAgentTokenGuardsAndJSON(t *testing.T) {
	database := setupTestDB(t)
	agent := Agent{Name: "node", AgentToken: TokenDigest("active"), EnrollToken: TokenDigest("pending")}
	require.NoError(t, database.DB.Create(&agent).Error)
	encoded, err := json.Marshal(agent)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "token")
	require.NotContains(t, string(encoded), "sha256:")
	for _, raw := range []string{"ak_plaintext", "sha256:short", "sha256:" + strings.Repeat("x", 64), TokenDigest("x") + "\x00hidden"} {
		require.Error(t, database.DB.Create(&Agent{Name: "invalid", EnrollToken: raw}).Error)
		require.Error(t, database.DB.Model(&agent).UpdateColumn("agent_token", raw).Error)
		require.Error(t, database.DB.Exec("UPDATE agents SET enroll_token = ? WHERE id = ?", raw, agent.ID).Error)
	}
	var stored Agent
	require.NoError(t, database.DB.First(&stored, "id = ?", agent.ID).Error)
	require.Equal(t, TokenDigest("active"), stored.AgentToken)
	require.Equal(t, TokenDigest("pending"), stored.EnrollToken)
}
