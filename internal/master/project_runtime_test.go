package master

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"beacon/internal/config"
	"beacon/internal/identity"
)

func TestReconcileProjectsOwnsWorkerLifecycle(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	paths, err := config.NewBeaconPaths()
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.CreateProjectStructure("demo"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths.GetProjectEnvFile("demo"), []byte("BEACON_PROJECT_NAME=demo\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pm, err := NewProcessManager(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer pm.Shutdown()
	var starts atomic.Int32
	pm.command = func(ctx context.Context, binary string, args ...string) *exec.Cmd {
		starts.Add(1)
		return exec.CommandContext(ctx, "sleep", "60")
	}
	project := identity.ProjectConfig{ID: "demo", ConfigPath: paths.GetProjectMonitorFile("demo"), DeploymentEnabled: true}
	if err := pm.ReconcileProjects([]identity.ProjectConfig{project}); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 1 {
		t.Fatalf("starts=%d; missing monitor must remain pending", starts.Load())
	}
	for i := 0; i < 3; i++ {
		if err := pm.ReconcileProjects([]identity.ProjectConfig{project}); err != nil {
			t.Fatal(err)
		}
	}
	if starts.Load() != 1 {
		t.Fatal("duplicate deployment watchers started")
	}
	if err := os.WriteFile(project.ConfigPath, []byte("device:\n  name: demo\nchecks: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := pm.ReconcileProjects([]identity.ProjectConfig{project}); err != nil {
		t.Fatal(err)
	}
	if starts.Load() != 2 {
		t.Fatal("monitor added later was not started")
	}
	pm.mu.RLock()
	deployment := pm.deployments["demo"]
	monitor := pm.children["demo"]
	pm.mu.RUnlock()
	project.DeploymentEnabled = false
	if err := pm.ReconcileProjects([]identity.ProjectConfig{project}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-deployment.done:
	default:
		t.Fatal("disabled deployment still running")
	}
	select {
	case <-monitor.done:
		t.Fatal("deployment opt-out stopped monitoring")
	default:
	}
	if err := pm.ReconcileProjects(nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-monitor.done:
	default:
		t.Fatal("removed monitor still running")
	}
	if len(pm.children) != 0 || len(pm.deployments) != 0 {
		t.Fatal("removed workers remain registered")
	}
}

func TestProjectReconcilerPicksUpLocalOnlyRegistration(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	if err := identity.WriteUserLocalInit("test", 0); err != nil {
		t.Fatal(err)
	}
	pm, err := NewProcessManager(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer pm.Shutdown()
	var starts atomic.Int32
	pm.command = func(ctx context.Context, binary string, args ...string) *exec.Cmd {
		starts.Add(1)
		return exec.CommandContext(ctx, "sleep", "60")
	}
	cache := NewStatusCache(pm, NewEventLog(), nil)
	stop := startProjectReconciler(context.Background(), pm, cache)
	defer stop()
	path := filepath.Join(t.TempDir(), "monitor.yml")
	if err := os.WriteFile(path, []byte("device:\n  name: demo\nchecks: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := identity.RegisterBootstrapProject("demo", path, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for starts.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("local-only master did not discover registration")
		case <-ticker.C:
		}
	}
	stop()
	if starts.Load() != 1 {
		t.Fatal("registration started duplicate workers")
	}
}
