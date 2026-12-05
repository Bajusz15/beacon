package state

import (
	"github.com/stretchr/testify/require"
	"path/filepath"
	"testing"
	"time"
)

func TestPinMigrationPersistenceAndUnpinReload(t *testing.T) {
	base := t.TempDir()
	legacy := NewStatus(filepath.Join(base, "myapp"))
	legacy.Set("v2", time.Now())
	current := NewProjectStatus(base, "myapp")
	tag, _ := current.Get()
	require.Equal(t, "v2", tag)
	require.NoError(t, current.SetPinned("v1"))
	poller := NewProjectStatus(base, "myapp")
	require.Equal(t, "v1", poller.Pinned())
	require.NoError(t, current.SetPinned(""))
	require.NoError(t, poller.Load())
	require.Empty(t, poller.Pinned())
}
