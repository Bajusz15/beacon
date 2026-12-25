//go:build !unix

package identity

import (
	"os"
	"sync"
)

// Non-Unix builds serialize in-process updates. Cross-process project supervision
// is supported on the Unix platforms used by the master service.
var configUpdateMu sync.Mutex

func lockConfigFile(*os.File) error { configUpdateMu.Lock(); return nil }
func unlockConfigFile(*os.File)     { configUpdateMu.Unlock() }
