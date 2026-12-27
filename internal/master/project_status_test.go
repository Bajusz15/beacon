package master

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"beacon/internal/identity"
	"github.com/stretchr/testify/require"
)

func TestStatusIncludesProjectsWithoutMonitorWorkers(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	pm, err := NewProcessManager(context.Background())
	require.NoError(t, err)
	t.Cleanup(pm.cancel)
	monitor := filepath.Join(t.TempDir(), "monitor.yml")
	disabled := false
	cfg := &identity.UserConfig{Projects: []identity.ProjectConfig{
		{ID: "szakitmost", ConfigPath: monitor},
		{ID: "disabled", ConfigPath: monitor, Enabled: &disabled},
		{ID: "unconfigured"},
	}}
	cache := NewStatusCache(pm, nil, cfg)
	children := cache.buildChildren()
	require.Len(t, children, 3)
	byName := map[string]ChildStatus{}
	for _, child := range children {
		byName[child.Name] = child
		require.Equal(t, "unknown", child.Status)
		require.Zero(t, child.Checks.Total)
	}
	require.Contains(t, byName["szakitmost"].Message, "is missing")
	require.Equal(t, "Monitoring disabled", byName["disabled"].Message)
	require.Contains(t, byName["unconfigured"].Message, "no config_path")
	require.NoError(t, os.WriteFile(monitor, []byte("checks: []\n"), 0600))
	children = cache.buildChildren()
	require.Equal(t, "Waiting for monitoring worker", children[0].Message)
	// An existing worker is represented once, using its IPC health rather than
	// adding a second placeholder for the registration.
	pm.children["szakitmost"] = &ChildProcess{ProjectID: "szakitmost", IPCDir: t.TempDir()}
	children = cache.buildChildren()
	require.Len(t, children, 3)
	for _, child := range children {
		if child.Name == "szakitmost" {
			require.Empty(t, child.Message)
		}
	}
}
