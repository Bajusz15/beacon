//go:build !unix

package master

import "os/exec"

func prepareDeploymentProcess(*exec.Cmd) {}
