package deploy

import (
	"beacon/internal/config"
	"beacon/internal/state"
	"errors"
	"github.com/stretchr/testify/require"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDeploymentLockRejectsConcurrentDeploy(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	cfg := &config.Config{LocalPath: filepath.Join(t.TempDir(), "app")}
	unlock, err := lockDeployment(cfg)
	require.NoError(t, err)
	_, err = lockDeployment(cfg)
	require.True(t, errors.Is(err, ErrDeploymentBusy))
	unlock()
	unlock, err = lockDeployment(cfg)
	require.NoError(t, err)
	unlock()
}
func TestPinnedRollbackSurvivesPollingAndFailedDeployRestoresCheckout(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git required")
	}
	base := t.TempDir()
	t.Setenv("BEACON_HOME", base)
	repo := filepath.Join(t.TempDir(), "repo")
	git := func(args ...string) {
		t.Helper()
		out, err := exec.Command("git", args...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	git("init", repo)
	git("-C", repo, "config", "user.email", "test@example.com")
	git("-C", repo, "config", "user.name", "Test")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "version"), []byte("v1"), 0600))
	git("-C", repo, "add", "version")
	git("-C", repo, "commit", "-m", "v1")
	git("-C", repo, "tag", "v1")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "version"), []byte("v2"), 0600))
	git("-C", repo, "commit", "-am", "v2")
	git("-C", repo, "tag", "v2")
	git("-C", repo, "branch", "v1") // Same-name branch must not override the selected tag.
	target := filepath.Join(t.TempDir(), "app")
	cfg := &config.Config{RepoURL: repo, LocalPath: target, ProjectName: "myapp", DeployCommand: "test -f version"}
	status := state.NewProjectStatus(base, "myapp")
	require.NoError(t, DeployPinned(cfg, "v1", status))
	initial, err := os.ReadFile(filepath.Join(target, "version"))
	require.NoError(t, err)
	require.Equal(t, "v1", string(initial))
	CheckForNewGitTag(cfg, status)
	tag, _ := status.Get()
	require.Equal(t, "v1", tag)
	require.Equal(t, "v1", status.Pinned())
	cfg.DeployCommand = "exit 7"
	require.Error(t, DeployPinned(cfg, "v2", status))
	data, err := os.ReadFile(filepath.Join(target, "version"))
	require.NoError(t, err)
	require.Equal(t, "v1", string(data))
	tag, _ = status.Get()
	require.Equal(t, "v1", tag)
	require.Equal(t, "v1", state.NewProjectStatus(base, "myapp").Pinned())
}
