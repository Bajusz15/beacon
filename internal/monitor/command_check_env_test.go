package monitor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"beacon/internal/util"

	"github.com/stretchr/testify/require"
)

// A command check for a project must run with the project's deploy environment
// (secure env file) so things like `docker compose ps` can interpolate required
// variables. Without this the check fails even though the deploy succeeds.
func TestCommandCheckEnv_InjectsSecureEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BEACON_HOME", home)

	projectDir := filepath.Join(home, "config", "projects", "beaconinfra")
	require.NoError(t, os.MkdirAll(projectDir, 0o755))

	secureEnv := filepath.Join(home, "secure.env")
	require.NoError(t, os.WriteFile(secureEnv,
		[]byte("DATABASE_URL=postgres://u:p@db/app\nJWT_SECRET=s3cret\n"), 0o600))

	localPath := filepath.Join(home, "proj")
	require.NoError(t, os.MkdirAll(localPath, 0o755))

	envFile := filepath.Join(projectDir, "env")
	require.NoError(t, os.WriteFile(envFile,
		[]byte("BEACON_LOCAL_PATH="+localPath+"\nBEACON_DEPLOY_CMD=BEACON_SECURE_ENV_PATH="+secureEnv+" ./deploy-production.sh\n"), 0o600))

	m := &Monitor{config: &Config{}, configPath: filepath.Join(projectDir, "monitor.yml")}

	env, dir := m.commandCheckEnv()
	require.NotNil(t, env)
	require.Equal(t, localPath, dir)
	require.Contains(t, env, "DATABASE_URL=postgres://u:p@db/app")
	require.Contains(t, env, "JWT_SECRET=s3cret")
}

func TestCommandCheckEnv_ProjectValuesAndLegacySecureEnv(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BEACON_HOME", home)
	t.Setenv("DATABASE_URL", "inherited")
	t.Setenv("PROJECT_ONLY", "parent")
	projectDir := filepath.Join(home, "config", "projects", "legacy")
	require.NoError(t, os.MkdirAll(projectDir, 0755))
	secure := filepath.Join(home, "secure.env")
	require.NoError(t, os.WriteFile(secure, []byte("DATABASE_URL=secure\nEXPANDED=${PROJECT_ONLY}\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "env"), []byte(
		"DATABASE_URL=project\nPROJECT_ONLY=child\nBEACON_SECRETS_ENABLED=false\nBEACON_LOCAL_PATH="+projectDir+"\nBEACON_DEPLOY_COMMAND=BEACON_SECURE_ENV_PATH="+secure+" ./deploy.sh\n"), 0600))
	m := &Monitor{ctx: context.Background(), config: &Config{}, configPath: filepath.Join(projectDir, "monitor.yml")}
	env, dir := m.commandCheckEnv()
	require.Equal(t, projectDir, dir)
	values := util.EnvSliceToMap(env)
	require.Equal(t, "secure", values["DATABASE_URL"])
	require.Equal(t, "child", values["PROJECT_ONLY"])
	require.Equal(t, "child", values["EXPANDED"])
	result := m.executeCommandCheck(CheckConfig{Cmd: `test "$DATABASE_URL" = secure && test "$PROJECT_ONLY" = child`})
	require.Equal(t, "up", result.Status, result.Error)
	require.Equal(t, "inherited", os.Getenv("DATABASE_URL"))
	require.Equal(t, "parent", os.Getenv("PROJECT_ONLY"))
}

func TestCommandCheckEnv_DirectProjectEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BEACON_HOME", home)
	projectDir := filepath.Join(home, "config", "projects", "direct")
	require.NoError(t, os.MkdirAll(projectDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(projectDir, "env"), []byte("DATABASE_URL=project-only\nBEACON_SECRETS_ENABLED=false\n"), 0600))
	m := &Monitor{ctx: context.Background(), config: &Config{}, configPath: filepath.Join(projectDir, "monitor.yml")}
	result := m.executeCommandCheck(CheckConfig{Cmd: `test "$DATABASE_URL" = project-only`})
	require.Equal(t, "up", result.Status, result.Error)
}

// With no project env file there is nothing project-specific to inject, so the
// check falls back to the inherited environment (nil env, empty dir).
func TestCommandCheckEnv_NoProjectContextFallsBack(t *testing.T) {
	home := t.TempDir()
	t.Setenv("BEACON_HOME", home)

	projectDir := filepath.Join(home, "config", "projects", "beaconinfra")
	require.NoError(t, os.MkdirAll(projectDir, 0o755))

	m := &Monitor{config: &Config{}, configPath: filepath.Join(projectDir, "monitor.yml")}

	env, dir := m.commandCheckEnv()
	require.Nil(t, env)
	require.Equal(t, "", dir)
}
