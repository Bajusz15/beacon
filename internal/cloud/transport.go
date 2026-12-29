package cloud

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

// TransportPolicy applies only to authenticated agent-to-gateway connections.
type TransportPolicy string

const (
	Compatible    TransportPolicy = "compatible"
	RequireHybrid TransportPolicy = "require-hybrid"
)

func ParseTransportPolicy(raw string) (TransportPolicy, error) {
	switch TransportPolicy(strings.TrimSpace(raw)) {
	case "", Compatible:
		return Compatible, nil
	case RequireHybrid:
		return RequireHybrid, nil
	default:
		return "", errors.New("cloud_tls_policy must be compatible or require-hybrid")
	}
}

// TransportError deliberately excludes URLs, query tokens and peer response bodies.
type TransportError struct {
	Code  string
	cause error
}

func (e *TransportError) Error() string           { return "cloud transport: " + e.Code }
func (e *TransportError) Unwrap() error           { return e.cause }
func transportError(code string, err error) error { return &TransportError{Code: code, cause: err} }

func hybrid(group tls.CurveID) bool {
	switch group {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	}
	return false
}

func transportTLS(policy TransportPolicy) (*tls.Config, error) {
	p, err := ParseTransportPolicy(string(policy))
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if p == RequireHybrid {
		// An explicit maintained group prevents fallback regardless of library defaults.
		cfg.MinVersion = tls.VersionTLS13
		cfg.CurvePreferences = []tls.CurveID{tls.X25519MLKEM768}
		// No client session cache: strict sessions always perform a full handshake.
		cfg.ClientSessionCache = nil
		cfg.SessionTicketsDisabled = true
		cfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if cs.Version != tls.VersionTLS13 || cs.CurveID != tls.X25519MLKEM768 || cs.DidResume {
				return transportError("hybrid TLS policy not satisfied", nil)
			}
			return nil
		}
		// Reject an operator's conflicting override, rather than silently ignoring it.
		value := ""
		for _, part := range strings.Split(os.Getenv("GODEBUG"), ",") {
			if k, v, ok := strings.Cut(part, "="); ok && k == "tlsmlkem" {
				value = v
			}
		}
		if value == "0" {
			return nil, transportError("require-hybrid conflicts with GODEBUG tlsmlkem=0", nil)
		}
	}
	return cfg, nil
}

// validateTransportURL validates schemes before credentials can leave the process.
func validateTransportURL(raw string, policy TransportPolicy, ws bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
		return transportError("invalid gateway URL", nil)
	}
	secure, plain := "https", "http"
	if ws {
		secure, plain = "wss", "ws"
	}
	if u.Scheme == secure {
		return nil
	}
	ip := net.ParseIP(u.Hostname())
	loopback := strings.EqualFold(u.Hostname(), "localhost") || (ip != nil && ip.IsLoopback())
	if u.Scheme == plain && loopback && policy == Compatible {
		return nil
	}
	return transportError("gateway requires encrypted transport (plaintext is loopback-only in compatible mode)", nil)
}

type policyTransport struct {
	base    *http.Transport
	policy  TransportPolicy
	channel string
}

func (t *policyTransport) CloseIdleConnections() { t.base.CloseIdleConnections() }
func (t *policyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	id := TransportDiagnostics.begin(t.channel, t.policy)
	if err := validateTransportURL(req.URL.String(), t.policy, false); err != nil {
		TransportDiagnostics.failed(t.channel, id)
		return nil, err
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		TransportDiagnostics.failed(t.channel, id)
		return nil, transportError("request failed", err)
	}
	// An HTTP observation describes this request, not a permanently live session.
	TransportDiagnostics.observed(t.channel, id, resp.TLS, false)
	return resp, nil
}

func NewHTTPClient(policy TransportPolicy, channel string, timeout time.Duration) (*http.Client, error) {
	p, err := ParseTransportPolicy(string(policy))
	if err != nil {
		return nil, err
	}
	cfg, err := transportTLS(p)
	if err != nil {
		return nil, err
	}
	base := http.DefaultTransport.(*http.Transport).Clone()
	base.TLSClientConfig = cfg
	return &http.Client{Timeout: timeout, CheckRedirect: RejectGatewayRedirect, Transport: &policyTransport{base: base, policy: p, channel: channel}}, nil
}

// DialWebSocket applies the same cloud policy to every WSS connection. Release
// must be called when the channel ends; it clears evidence for this generation.
// A nil proxy preserves callers that did not previously use environment proxies.
func DialWebSocket(ctx context.Context, raw string, headers http.Header, policy TransportPolicy, channel string, timeout time.Duration, proxy func(*http.Request) (*url.URL, error)) (*websocket.Conn, func(), error) {
	cfg, err := transportTLS(policy)
	if err != nil {
		return nil, func() {}, err
	}
	return dialWebSocket(ctx, raw, headers, policy, channel, timeout, proxy, cfg)
}

func dialWebSocket(ctx context.Context, raw string, headers http.Header, policy TransportPolicy, channel string, timeout time.Duration, proxy func(*http.Request) (*url.URL, error), cfg *tls.Config) (*websocket.Conn, func(), error) {
	p, err := ParseTransportPolicy(string(policy))
	if err != nil {
		return nil, func() {}, err
	}
	id := TransportDiagnostics.begin(channel, p)
	fail := func(err error) (*websocket.Conn, func(), error) {
		TransportDiagnostics.failed(channel, id)
		return nil, func() {}, err
	}
	if err := validateTransportURL(raw, p, true); err != nil {
		return fail(err)
	}
	dialer := websocket.Dialer{HandshakeTimeout: timeout, Proxy: proxy, TLSClientConfig: cfg}
	conn, resp, err := dialer.DialContext(ctx, raw, headers)
	if err != nil {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		return fail(transportError("websocket connection failed", err))
	}
	var state *tls.ConnectionState
	if tc, ok := conn.UnderlyingConn().(*tls.Conn); ok {
		cs := tc.ConnectionState()
		state = &cs
	}
	TransportDiagnostics.observed(channel, id, state, true)
	return conn, func() { TransportDiagnostics.disconnected(channel, id) }, nil
}

// ValidateTransportPolicy is also called when loading/saving device configuration.
func ValidateTransportPolicy(raw, gateway string) error {
	p, err := ParseTransportPolicy(raw)
	if err != nil {
		return err
	}
	if _, err = transportTLS(p); err != nil {
		return err
	}
	if gateway != "" {
		return validateTransportURL(gateway, p, false)
	}
	return nil
}

// ValidateTerminalOrigin prevents a command from forwarding credentials to a
// different origin. Paths and session-token queries remain server-selected.
func ValidateTerminalOrigin(raw, gateway string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return transportError("invalid terminal URL", nil)
	}
	g, err := url.Parse(gateway)
	if err != nil {
		return transportError("invalid gateway URL", nil)
	}
	scheme := "wss"
	if g.Scheme == "http" {
		scheme = "ws"
	}
	port := func(u *url.URL) string {
		if u.Port() != "" {
			return u.Port()
		}
		if u.Scheme == "https" || u.Scheme == "wss" {
			return "443"
		}
		return "80"
	}
	if u.Scheme != scheme || !strings.EqualFold(u.Hostname(), g.Hostname()) || port(u) != port(g) {
		return transportError("terminal URL must use the configured gateway origin", nil)
	}
	return nil
}

// TerminalWebSocketURL retains the command's session path/query but constructs
// the network destination from local gateway configuration, never the command.
func TerminalWebSocketURL(raw, gateway string) (string, error) {
	if err := ValidateTerminalOrigin(raw, gateway); err != nil {
		return "", err
	}
	command, err := url.Parse(raw)
	if err != nil || command.User != nil || command.Fragment != "" {
		return "", transportError("invalid terminal URL", nil)
	}
	base, err := NormalizeGatewayURL(gateway)
	if err != nil {
		return "", transportError("invalid gateway URL", nil)
	}
	configured, _ := url.Parse(base)
	scheme := "wss"
	if configured.Scheme == "http" {
		scheme = "ws"
	}
	destination := url.URL{Scheme: scheme, Host: configured.Host, Path: command.Path, RawPath: command.RawPath, RawQuery: command.RawQuery}
	return destination.String(), nil
}
