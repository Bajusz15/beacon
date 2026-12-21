package master

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"beacon/internal/identity"
	"beacon/internal/ipc"
)

const (
	maxRestarts  = 5
	maxBackoff   = 60 * time.Second
	shutdownWait = 10 * time.Second
)

// ChildProcess represents a spawned child agent process.
type ChildProcess struct {
	ProjectID  string
	ConfigPath string
	IPCDir     string
	Cmd        *exec.Cmd
	StartedAt  time.Time
	Restarts   int
	Failed     bool // Set to true if max restarts exceeded
	Deployment bool
	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
}

// ProcessManager manages child agent processes.
type ProcessManager struct {
	mu          sync.RWMutex
	children    map[string]*ChildProcess
	deployments map[string]*ChildProcess
	ctx         context.Context
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	ipcBase     string
	eventLog    *EventLog // may be nil; set by Run() after construction
	command     func(context.Context, string, ...string) *exec.Cmd
}

// NewProcessManager creates a new process manager.
func NewProcessManager(ctx context.Context) (*ProcessManager, error) {
	ipcBase, err := ipc.IPCDir()
	if err != nil {
		return nil, fmt.Errorf("get IPC dir: %w", err)
	}

	childCtx, cancel := context.WithCancel(ctx)

	return &ProcessManager{
		children:    make(map[string]*ChildProcess),
		deployments: make(map[string]*ChildProcess),
		ctx:         childCtx,
		cancel:      cancel,
		ipcBase:     ipcBase,
	}, nil
}

// SpawnAll spawns child agents for all enabled projects.
func (pm *ProcessManager) SpawnAll(projects []identity.ProjectConfig) {
	for _, project := range projects {
		if !pm.isProjectEnabled(project) {
			logger.Infof("Project %s is disabled, skipping", project.ID)
			continue
		}

		if err := pm.Spawn(project); err != nil {
			logger.Infof("Failed to start project %s: %v", project.ID, err)
		}
	}
}

// isProjectEnabled returns true if the project should be spawned.
// Projects are enabled by default if Enabled is not explicitly set.
func (pm *ProcessManager) isProjectEnabled(project identity.ProjectConfig) bool {
	if project.ID == "" || project.ConfigPath == "" {
		return false
	}

	// Default: enabled when omitted.
	if project.Enabled == nil {
		return true
	}
	return *project.Enabled
}

// Spawn starts a child agent for the given project.
func (pm *ProcessManager) Spawn(project identity.ProjectConfig) error {
	pm.mu.Lock()
	defer pm.mu.Unlock()

	// Check if already running
	if existing, ok := pm.children[project.ID]; ok && !existing.Failed {
		return fmt.Errorf("child for project %s already running", project.ID)
	}

	// Create IPC directory
	ipcDir := filepath.Join(pm.ipcBase, project.ID)
	if err := os.MkdirAll(ipcDir, 0755); err != nil {
		return fmt.Errorf("create IPC dir: %w", err)
	}

	child := &ChildProcess{
		ProjectID:  project.ID,
		ConfigPath: project.ConfigPath,
		IPCDir:     ipcDir,
		done:       make(chan struct{}),
	}
	child.ctx, child.cancel = context.WithCancel(pm.ctx)

	if err := pm.spawnChild(child); err != nil {
		child.cancel()
		return err
	}

	pm.children[project.ID] = child

	// Start watcher goroutine
	pm.wg.Add(1)
	go pm.watchChild(child)

	logger.Infof("Started project %s (PID %d)", project.ID, child.Cmd.Process.Pid)
	return nil
}

// spawnChild starts the child process.
func (pm *ProcessManager) spawnChild(child *ChildProcess) error {
	// Get the path to the current executable
	execPath, err := os.Executable()
	if err != nil {
		return fmt.Errorf("get executable path: %w", err)
	}

	command := pm.command
	if command == nil {
		command = exec.CommandContext
	}
	args := []string{"agent",
		"--project-id", child.ProjectID,
		"--config", child.ConfigPath,
		"--ipc-dir", child.IPCDir,
	}
	if child.Deployment {
		args = []string{"deploy", "--project", child.ProjectID, "--managed"}
	}
	cmd := command(child.ctx, execPath, args...)
	if child.Deployment {
		prepareDeploymentProcess(cmd)
	}

	// Inherit stdout/stderr for logging
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start child: %w", err)
	}

	child.Cmd = cmd
	child.StartedAt = time.Now()

	return nil
}

// watchChild watches a child process and restarts it on crash.
func (pm *ProcessManager) watchChild(child *ChildProcess) {
	defer pm.wg.Done()
	defer close(child.done)

	for {
		// Wait for the process to exit
		err := child.Cmd.Wait()

		// Check if we're shutting down
		select {
		case <-child.ctx.Done():
			logger.Infof("Project %s exited during shutdown", child.ProjectID)
			return
		default:
		}

		// Child crashed or exited unexpectedly
		exitCode := -1
		if child.Cmd.ProcessState != nil {
			exitCode = child.Cmd.ProcessState.ExitCode()
		}
		logger.Infof("Project %s exited (code=%d, err=%v)", child.ProjectID, exitCode, err)

		pm.mu.Lock()
		child.Restarts++

		if child.Restarts > maxRestarts {
			logger.Infof("Project %s exceeded max restarts (%d), giving up", child.ProjectID, maxRestarts)
			child.Failed = true
			pm.mu.Unlock()
			return
		}

		// Calculate backoff: 2^restarts seconds, capped at maxBackoff
		backoff := time.Duration(1<<uint(child.Restarts)) * time.Second
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
		pm.mu.Unlock()

		logger.Infof("Restarting project %s in %v (attempt %d/%d)", child.ProjectID, backoff, child.Restarts, maxRestarts)

		// Wait for backoff
		select {
		case <-child.ctx.Done():
			return
		case <-time.After(backoff):
		}

		// Respawn
		pm.mu.Lock()
		if child.ctx.Err() != nil {
			pm.mu.Unlock()
			return
		}
		if err := pm.spawnChild(child); err != nil {
			logger.Infof("Failed to restart project %s: %v", child.ProjectID, err)
			child.Failed = true
			pm.mu.Unlock()
			return
		}
		logger.Infof("Restarted project %s (PID %d)", child.ProjectID, child.Cmd.Process.Pid)
		pm.mu.Unlock()

		if pm.eventLog != nil {
			pm.eventLog.Append(Event{
				Timestamp: time.Now(),
				Type:      EventRestart,
				Child:     child.ProjectID,
				Message:   fmt.Sprintf("project restarted (attempt %d)", child.Restarts),
			})
		}
	}
}

// Shutdown gracefully stops all child processes.
func (pm *ProcessManager) Shutdown() {
	logger.Infof("Stopping all projects...")

	// Cancel context to stop respawn attempts
	pm.cancel()

	pm.mu.RLock()
	children := make([]*ChildProcess, 0, len(pm.children))
	for _, child := range pm.children {
		if child.Cmd != nil && child.Cmd.Process != nil {
			children = append(children, child)
		}
	}
	pm.mu.RUnlock()

	// Send SIGTERM to all children
	for _, child := range children {
		logger.Infof("Stopping project %s (PID %d)", child.ProjectID, child.Cmd.Process.Pid)
		_ = child.Cmd.Process.Signal(os.Interrupt)
	}

	// Wait for children with timeout
	done := make(chan struct{})
	go func() {
		pm.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		logger.Infof("All projects stopped gracefully")
	case <-time.After(shutdownWait):
		logger.Infof("Timeout waiting for projects to stop, forcing shutdown")
		for _, child := range children {
			if child.Cmd.ProcessState == nil {
				_ = child.Cmd.Process.Kill()
			}
		}
	}

	// Cleanup IPC directories (optional - could keep for debugging)
	// for _, child := range children {
	// 	_ = os.RemoveAll(child.IPCDir)
	// }
}

// GetChildren returns a snapshot of all child processes.
func (pm *ProcessManager) GetChildren() map[string]*ChildProcess {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	result := make(map[string]*ChildProcess, len(pm.children))
	for k, v := range pm.children {
		// Copy to avoid race conditions
		result[k] = &ChildProcess{
			ProjectID:  v.ProjectID,
			ConfigPath: v.ConfigPath,
			IPCDir:     v.IPCDir,
			StartedAt:  v.StartedAt,
			Restarts:   v.Restarts,
			Failed:     v.Failed,
		}
	}
	return result
}

// GetChildPIDs returns a map of project ID to PID for all live, non-failed children.
func (pm *ProcessManager) GetChildPIDs() map[string]int {
	pm.mu.RLock()
	defer pm.mu.RUnlock()
	pids := make(map[string]int, len(pm.children))
	for id, child := range pm.children {
		if child.Cmd != nil && child.Cmd.Process != nil && !child.Failed {
			pids[id] = child.Cmd.Process.Pid
		}
	}
	return pids
}

// GetIPCReaders returns IPC readers for all children (for health aggregation).
func (pm *ProcessManager) GetIPCReaders() map[string]*ipc.Reader {
	pm.mu.RLock()
	defer pm.mu.RUnlock()

	readers := make(map[string]*ipc.Reader, len(pm.children))
	for projectID, child := range pm.children {
		readers[projectID] = ipc.NewReader(child.IPCDir)
	}
	return readers
}
