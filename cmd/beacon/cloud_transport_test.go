package main

import (
	"beacon/internal/identity"
	"bytes"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestCloudTransportPolicyCommand(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	require.NoError(t, identity.WriteUserLocalInit("fixture", 0))
	cmd := createCloudCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"transport-policy", "require-hybrid"})
	require.NoError(t, cmd.Execute())
	cfg, err := identity.LoadUserConfig()
	require.NoError(t, err)
	require.EqualValues(t, "require-hybrid", cfg.CloudTLSPolicy)
	require.Contains(t, out.String(), "Restart Beacon")
	cmd = createCloudCommand()
	cmd.SetArgs([]string{"transport-policy", "typo"})
	require.Error(t, cmd.Execute())
	cfg, err = identity.LoadUserConfig()
	require.NoError(t, err)
	require.EqualValues(t, "require-hybrid", cfg.CloudTLSPolicy)
}
