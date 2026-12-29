package terminal

import "beacon/internal/cloud"

// RunConfig is passed to RunSession for a terminal_open command.
type RunConfig struct {
	TLSPolicy  cloud.TransportPolicy
	GatewayURL string
	WSURL      string
	APIKey     string
	DeviceName string
	CommandID  string
}
