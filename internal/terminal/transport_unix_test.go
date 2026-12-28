//go:build unix

package terminal

import (
	"beacon/internal/cloud"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestTerminalRefusesPlaintextAndWrongOriginBeforeShell(t *testing.T) {
	err := RunSession(RunConfig{WSURL: "ws://127.0.0.1:1/ws?token=fixture", GatewayURL: "http://127.0.0.1:1/api", APIKey: "fixture", TLSPolicy: cloud.RequireHybrid})
	require.ErrorContains(t, err, "requires encrypted transport")
	err = RunSession(RunConfig{WSURL: "wss://other.invalid/ws?token=fixture", GatewayURL: "https://gateway.invalid/api", APIKey: "fixture"})
	require.ErrorContains(t, err, "configured gateway origin")
	require.NotContains(t, err.Error(), "token=")
}
