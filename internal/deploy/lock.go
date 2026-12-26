package deploy

import (
	"beacon/internal/config"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

var ErrDeploymentBusy = errors.New("another deployment is already running for this project")
var deploymentLocks sync.Map

func lockDeployment(cfg *config.Config) (func(), error) {
	path, err := filepath.Abs(cfg.LocalPath)
	if err != nil {
		return nil, err
	}
	if cfg.LocalPath == "" || path == string(filepath.Separator) {
		return nil, errors.New("deployment requires a safe local project path")
	}
	value, _ := deploymentLocks.LoadOrStore(path, &sync.Mutex{})
	mutex := value.(*sync.Mutex)
	if !mutex.TryLock() {
		return nil, ErrDeploymentBusy
	}
	base, err := config.BeaconHomeDir()
	if err != nil {
		mutex.Unlock()
		return nil, err
	}
	dir := filepath.Join(base, "locks")
	if err := os.MkdirAll(dir, 0700); err != nil {
		mutex.Unlock()
		return nil, err
	}
	file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("deploy-%x.lock", sha256.Sum256([]byte(path)))), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		mutex.Unlock()
		return nil, err
	}
	if err := lockDeploymentFile(file); err != nil {
		_ = file.Close()
		mutex.Unlock()
		return nil, ErrDeploymentBusy
	}
	return func() { _ = file.Close(); mutex.Unlock() }, nil
}
