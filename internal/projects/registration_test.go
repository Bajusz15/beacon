package projects

import (
	"os"
	"path/filepath"
	"testing"

	"beacon/internal/identity"
	"github.com/stretchr/testify/require"
)

func TestAddExistingProjectRegistersMonitoringWithoutDeployment(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	pm, err := NewProjectManager()
	require.NoError(t, err)
	location := t.TempDir()
	configDir := t.TempDir()
	envPath := filepath.Join(configDir, "env")
	require.NoError(t, os.WriteFile(envPath, []byte("PRESERVE=existing\n"), 0600))
	require.NoError(t, pm.AddProject("existing", location, configDir))
	uc, err := identity.LoadUserConfig()
	require.NoError(t, err)
	require.Len(t, uc.Projects, 1)
	require.Equal(t, filepath.Join(configDir, "monitor.yml"), uc.Projects[0].ConfigPath)
	require.False(t, uc.Projects[0].DeploymentEnabled)
	require.Nil(t, uc.Projects[0].Enabled)
	require.NoError(t, identity.RegisterBootstrapProject("existing", uc.Projects[0].ConfigPath, true))
	uc, err = identity.LoadUserConfig()
	require.NoError(t, err)
	disabled := false
	uc.Projects[0].Enabled = &disabled
	require.NoError(t, uc.Save())
	require.NoError(t, pm.AddProject("existing", location, configDir))
	uc, err = identity.LoadUserConfig()
	require.NoError(t, err)
	require.Len(t, uc.Projects, 1)
	require.True(t, uc.Projects[0].DeploymentEnabled)
	require.NotNil(t, uc.Projects[0].Enabled)
	require.False(t, *uc.Projects[0].Enabled)
	data, err := os.ReadFile(envPath)
	require.NoError(t, err)
	require.Equal(t, "PRESERVE=existing\n", string(data))
}

func TestAddCommandReturnsRegistrationFailure(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BEACON_HOME", home)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte("projects: [broken"), 0600))
	pm, err := NewProjectManager()
	require.NoError(t, err)
	cmd := createAddCommand(pm)
	cmd.SetArgs([]string{"existing", "--location", t.TempDir()})
	require.Error(t, cmd.Execute())
}
