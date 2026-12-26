//go:build unix

package deploy

import (
	"os"
	"syscall"
)

func lockDeploymentFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}
