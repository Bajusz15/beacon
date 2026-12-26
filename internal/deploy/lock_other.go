//go:build !unix

package deploy

import "os"

// Linux/macOS also serialize deployments across processes; other targets retain the process mutex.
func lockDeploymentFile(*os.File) error { return nil }
