package master

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"beacon/internal/config"
	"beacon/internal/identity"
)

const projectReconcileInterval = 2 * time.Second

// ReconcileProjects applies durable project registrations without restarting the
// master. Only this process starts/supervises project workers; no systemd is used.
func (pm *ProcessManager) ReconcileProjects(projects []identity.ProjectConfig) error {
	paths, err := config.NewBeaconPaths()
	if err != nil {
		return err
	}
	wanted := make(map[string]identity.ProjectConfig)
	for _, project := range projects {
		if err := paths.ValidateProjectName(project.ID); err != nil {
			return err
		}
		if pm.isProjectEnabled(project) {
			wanted[project.ID] = project
		}
	}
	// Stop removed/disabled workers before allowing replacements to start.
	pm.stopUnwanted(pm.children, wanted, false)
	pm.stopUnwanted(pm.deployments, wanted, true)
	var errs []error
	for _, project := range wanted {
		pm.mu.RLock()
		_, monitored := pm.children[project.ID]
		_, deployed := pm.deployments[project.ID]
		pm.mu.RUnlock()
		if !monitored {
			if _, err := os.Stat(project.ConfigPath); err == nil {
				if err := pm.Spawn(project); err != nil {
					errs = append(errs, err)
				}
			} else if !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("project %s monitor: %w", project.ID, err))
			}
		}
		if project.DeploymentEnabled && !deployed {
			if _, err := os.Stat(paths.GetProjectEnvFile(project.ID)); err != nil {
				errs = append(errs, fmt.Errorf("project %s environment: %w", project.ID, err))
				continue
			}
			if err := pm.spawnDeployment(project.ID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (pm *ProcessManager) spawnDeployment(id string) error {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if pm.ctx.Err() != nil {
		return pm.ctx.Err()
	}
	if _, exists := pm.deployments[id]; exists {
		return nil
	}
	child := &ChildProcess{ProjectID: id, Deployment: true, done: make(chan struct{})}
	child.ctx, child.cancel = context.WithCancel(pm.ctx)
	if err := pm.spawnChild(child); err != nil {
		child.cancel()
		return err
	}
	pm.deployments[id] = child
	pm.wg.Add(1)
	go pm.watchChild(child)
	return nil
}

func (pm *ProcessManager) stopUnwanted(workers map[string]*ChildProcess, wanted map[string]identity.ProjectConfig, deployment bool) {
	pm.mu.Lock()
	var stopped []*ChildProcess
	for id, child := range workers {
		project, exists := wanted[id]
		keep := exists
		if deployment {
			keep = keep && project.DeploymentEnabled
		} else {
			keep = keep && child.ConfigPath == project.ConfigPath
		}
		if !keep {
			child.cancel()
			stopped = append(stopped, child)
			delete(workers, id)
		}
	}
	pm.mu.Unlock()
	for _, child := range stopped {
		<-child.done
	}
}

// File-backed registration is the local update channel. Poll independently of
// cloud heartbeats so local-only masters pick up config and newly added monitors.
func startProjectReconciler(ctx context.Context, pm *ProcessManager, cache *StatusCache) func() {
	ctx, cancel := context.WithCancel(ctx)
	reconcile := func() {
		uc, err := identity.LoadUserConfig()
		if err != nil {
			logger.Infof("Project registration reload: %v", err)
			return
		}
		if uc == nil {
			return
		}
		if err := pm.ReconcileProjects(uc.Projects); err != nil {
			logger.Infof("Project reconciliation: %v", err)
		}
		cache.UpdateConfig(uc)
	}
	reconcile()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(projectReconcileInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				reconcile()
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { cancel(); <-done }) }
}
