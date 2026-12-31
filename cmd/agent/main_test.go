package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnrollReturnsCmdAgentConfig(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		require.NoError(t, json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": map[string]string{
				"agent_id":    "agent-1",
				"agent_token": "ak_test",
			},
		}))
	}))
	t.Cleanup(server.Close)

	cfg, err := enroll(server.URL, "ek_test", filepath.Join(t.TempDir(), "agent.yaml"))

	require.NoError(t, err)
	assert.Equal(t, &AgentConfig{
		Server:     server.URL,
		AgentID:    "agent-1",
		AgentToken: "ak_test",
	}, cfg)
}

func TestRunAgentEnrollOnlyEnrollsAndExits(t *testing.T) {
	var enrolled bool
	var clientStarted bool
	configPath := filepath.Join(t.TempDir(), "agent.yaml")

	err := runAgent(context.Background(), []string{
		"--enroll-only",
		"--server", "https://master.example.com",
		"--token", "ek_test",
		"--config", configPath,
	}, agentRuntime{
		loadConfig: func(string) (*AgentConfig, error) {
			return nil, errors.New("config should not be loaded for enroll-only")
		},
		enroll: func(server, token, path string) (*AgentConfig, error) {
			enrolled = true
			assert.Equal(t, "https://master.example.com", server)
			assert.Equal(t, "ek_test", token)
			assert.Equal(t, configPath, path)
			return &AgentConfig{Server: server, AgentID: "agent-1", AgentToken: "ak_test"}, nil
		},
		runClient: func(context.Context, *AgentConfig) error {
			clientStarted = true
			return nil
		},
	})

	require.NoError(t, err)
	assert.True(t, enrolled)
	assert.False(t, clientStarted)
}

func TestRunAgentEnrollOnlyRequiresServerAndToken(t *testing.T) {
	err := runAgent(context.Background(), []string{"--enroll-only"}, agentRuntime{})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "--server and --token")
}

func TestRunAgentHelpReturnsNil(t *testing.T) {
	err := runAgent(context.Background(), []string{"--help"}, agentRuntime{})

	require.NoError(t, err)
}

func TestAgentConfigAutoUpdateDefault(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "agent.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("server: https://master\nagent_id: a1\nagent_token: tok\n"), 0600))

	cfg, err := loadConfig(configPath)
	require.NoError(t, err)
	assert.Nil(t, cfg.AutoUpdate)
	assert.Empty(t, cfg.GitHubProxy)
}

func TestAgentConfigAutoUpdateDisabled(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "agent.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("server: https://master\nagent_id: a1\nagent_token: tok\nauto_update: false\ngithub_proxy: https://proxy.example.com\n"), 0600))

	cfg, err := loadConfig(configPath)
	require.NoError(t, err)
	require.NotNil(t, cfg.AutoUpdate)
	assert.False(t, *cfg.AutoUpdate)
	if newAgentUpdater(cfg) != nil {
		t.Fatal("disabled updater must be a nil interface, not a typed nil pointer")
	}
	assert.Equal(t, "https://proxy.example.com", cfg.GitHubProxy)
}

func TestRunAgentIsolatesStateWithConfig(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		dir := t.TempDir()
		config := filepath.Join(dir, "node.yaml")
		if !fresh {
			require.NoError(t, os.WriteFile(config, []byte("server: https://master\nconfigdir: /ignored\n"), 0600))
		}
		started := false
		err := runAgent(t.Context(), []string{"--config", config, "--server", "https://master", "--token", "ek_test"}, agentRuntime{
			loadConfig: loadConfig,
			enroll: func(_, _, path string) (*AgentConfig, error) {
				require.True(t, fresh)
				require.Equal(t, config, path)
				return &AgentConfig{}, nil
			},
			runClient: func(_ context.Context, cfg *AgentConfig) error {
				started = true
				require.Equal(t, dir, cfg.ConfigDir)
				return nil
			},
		})
		require.NoError(t, err)
		require.True(t, started)
	}
}

func TestConfigPathForInstall(t *testing.T) {
	dir := t.TempDir()
	current, legacy := filepath.Join(dir, "current"), filepath.Join(dir, "old")
	require.Equal(t, current, configPathForInstall(current, legacy))
	require.NoError(t, os.WriteFile(legacy, []byte("old"), 0600))
	require.Equal(t, legacy, configPathForInstall(current, legacy))
	require.NoError(t, os.WriteFile(current, nil, 0600))
	require.Equal(t, current, configPathForInstall(current, legacy))
}
