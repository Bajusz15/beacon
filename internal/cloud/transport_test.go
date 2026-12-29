package cloud

import (
	"beacon/internal/audit"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

func fixture(t *testing.T, group tls.CurveID, version uint16, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.TLS = &tls.Config{MinVersion: version, MaxVersion: version, CurvePreferences: []tls.CurveID{group}}
	s.StartTLS()
	t.Cleanup(s.Close)
	return s
}
func trust(s *httptest.Server) *x509.CertPool {
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	return pool
}
func trustedHTTP(t *testing.T, p TransportPolicy, s *httptest.Server) *http.Client {
	t.Helper()
	c, err := NewHTTPClient(p, "test_http", time.Second*3)
	require.NoError(t, err)
	c.Transport.(*policyTransport).base.TLSClientConfig.RootCAs = trust(s)
	t.Cleanup(c.CloseIdleConnections)
	return c
}
func observation(t *testing.T, channel string) TransportObservation {
	t.Helper()
	for _, v := range TransportDiagnostics.Snapshot() {
		if v.Channel == channel {
			return v
		}
	}
	t.Fatal("missing diagnostic")
	return TransportObservation{}
}

func TestHTTPTransportNegotiationAndCredentialBoundary(t *testing.T) {
	for _, tc := range []struct {
		name       string
		group      tls.CurveID
		version    uint16
		policy     TransportPolicy
		success    bool
		protection string
	}{
		{"hybrid_strict", tls.X25519MLKEM768, tls.VersionTLS13, RequireHybrid, true, "hybrid"},
		{"hybrid_compatible", tls.X25519MLKEM768, tls.VersionTLS13, Compatible, true, "hybrid"},
		{"classical_compatible", tls.X25519, tls.VersionTLS13, Compatible, true, "other_tls"},
		{"classical_strict", tls.X25519, tls.VersionTLS13, RequireHybrid, false, "unknown"},
		{"tls12_compatible", tls.CurveP256, tls.VersionTLS12, Compatible, true, "other_tls"},
		{"tls12_strict", tls.CurveP256, tls.VersionTLS12, RequireHybrid, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			s := fixture(t, tc.group, tc.version, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				require.Equal(t, "fixture-secret", r.Header.Get("X-API-Key"))
				w.WriteHeader(200)
			})
			c := trustedHTTP(t, tc.policy, s)
			req, _ := http.NewRequest("GET", s.URL, nil)
			req.Header.Set("X-API-Key", "fixture-secret")
			resp, err := c.Do(req)
			if !tc.success {
				require.Error(t, err)
				require.Zero(t, requests.Load())
				require.Equal(t, "failed", observation(t, "test_http").State)
				return
			}
			require.NoError(t, err)
			_ = resp.Body.Close()
			require.EqualValues(t, 1, requests.Load())
			v := observation(t, "test_http")
			require.Equal(t, tc.protection, v.Protection)
			require.Equal(t, tc.group.String(), v.Group)
			require.Equal(t, tc.policy == RequireHybrid, v.PolicyEnforced)
			require.False(t, v.Resumed)
		})
	}
}

func TestWSSNegotiationAndDisconnectClearsEvidence(t *testing.T) {
	for _, p := range []TransportPolicy{Compatible, RequireHybrid} {
		for _, group := range []tls.CurveID{tls.X25519MLKEM768, tls.X25519} {
			t.Run(string(p)+"/"+group.String(), func(t *testing.T) {
				var requests atomic.Int32
				s := fixture(t, group, tls.VersionTLS13, func(w http.ResponseWriter, r *http.Request) {
					requests.Add(1)
					require.Equal(t, "fixture-secret", r.Header.Get("X-API-Key"))
					c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
					if err != nil {
						return
					}
					defer c.Close()
					_, _, _ = c.ReadMessage()
				})
				cfg, err := transportTLS(p)
				require.NoError(t, err)
				cfg.RootCAs = trust(s)
				headers := http.Header{"X-API-Key": []string{"fixture-secret"}}
				c, release, err := dialWebSocket(context.Background(), "wss"+strings.TrimPrefix(s.URL, "https"), headers, p, "test_ws", 3*time.Second, nil, cfg)
				if p == RequireHybrid && group == tls.X25519 {
					require.Error(t, err)
					require.Zero(t, requests.Load())
					return
				}
				require.NoError(t, err)
				v := observation(t, "test_ws")
				require.Equal(t, "connected", v.State)
				require.Equal(t, group.String(), v.Group)
				require.NoError(t, c.Close())
				release()
				v = observation(t, "test_ws")
				require.Equal(t, "disconnected", v.State)
				require.Equal(t, "unknown", v.Protection)
				require.Empty(t, v.Group)
				require.Nil(t, v.ObservedAt)
				require.False(t, v.PolicyEnforced)
			})
		}
	}
}

func TestGatewayURLAndPolicyValidation(t *testing.T) {
	for _, tc := range []struct {
		url string
		p   TransportPolicy
		ws  bool
		ok  bool
	}{
		{"https://gateway.test/api", RequireHybrid, false, true},
		{"http://127.0.0.1/api", Compatible, false, true},
		{"http://127.0.0.1/api", RequireHybrid, false, false},
		{"http://example.test/api", Compatible, false, false},
		{"ws://[::1]:42/ws", Compatible, true, true},
		{"ws://[::1]:42/ws", RequireHybrid, true, false},
		{"wss://user:secret@example.test/ws", Compatible, true, false},
		{"https://example.test/#secret", Compatible, false, false},
	} {
		err := validateTransportURL(tc.url, tc.p, tc.ws)
		require.Equal(t, tc.ok, err == nil, tc.url)
	}
	_, err := NewHTTPClient("typo", "test", time.Second)
	require.Error(t, err)
	t.Setenv("GODEBUG", "tlsmlkem=0")
	_, err = NewHTTPClient(RequireHybrid, "test", time.Second)
	require.ErrorContains(t, err, "conflicts")
	_, err = NewHTTPClient(Compatible, "test", time.Second)
	require.NoError(t, err)
}

func TestStrictPlaintextRefusalBeforeRequest(t *testing.T) {
	var seen atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen.Add(1) }))
	defer s.Close()
	c, err := NewHTTPClient(RequireHybrid, "plaintext", time.Second)
	require.NoError(t, err)
	_, err = c.Get(s.URL)
	require.Error(t, err)
	require.Zero(t, seen.Load())
	_, _, err = DialWebSocket(context.Background(), "ws"+strings.TrimPrefix(s.URL, "http"), nil, RequireHybrid, "plaintext_ws", time.Second, nil)
	require.Error(t, err)
	require.Zero(t, seen.Load())
}

func TestCertificateValidationAndRedirectBoundaries(t *testing.T) {
	for _, p := range []TransportPolicy{Compatible, RequireHybrid} {
		t.Run(string(p), func(t *testing.T) {
			var received atomic.Int32
			s := fixture(t, tls.X25519MLKEM768, tls.VersionTLS13, func(w http.ResponseWriter, r *http.Request) { received.Add(1) })
			c, err := NewHTTPClient(p, "untrusted", time.Second)
			require.NoError(t, err)
			_, err = c.Get(s.URL)
			require.Error(t, err)
			require.Zero(t, received.Load())
			c = trustedHTTP(t, p, s)
			c.Transport.(*policyTransport).base.TLSClientConfig.ServerName = "wrong.invalid"
			_, err = c.Get(s.URL)
			require.Error(t, err)
			require.Zero(t, received.Load())
			cfg, _ := transportTLS(p)
			_, _, err = dialWebSocket(context.Background(), "wss"+strings.TrimPrefix(s.URL, "https"), nil, p, "untrusted_ws", time.Second, nil, cfg)
			require.Error(t, err)
			require.Zero(t, received.Load())
		})
	}
	var targetSeen atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetSeen.Add(1) }))
	defer target.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer s.Close()
	c, err := NewHTTPClient(Compatible, "redirect", time.Second)
	require.NoError(t, err)
	resp, err := c.Get(s.URL)
	require.NoError(t, err)
	require.Equal(t, 302, resp.StatusCode)
	resp.Body.Close()
	require.Zero(t, targetSeen.Load())
	_, _, err = DialWebSocket(context.Background(), "ws"+strings.TrimPrefix(s.URL, "http"), nil, Compatible, "redirect_ws", time.Second, nil)
	require.Error(t, err)
	require.Zero(t, targetSeen.Load())
}

func TestStrictDoesNotResumeAndCancellation(t *testing.T) {
	s := fixture(t, tls.X25519MLKEM768, tls.VersionTLS13, func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	c := trustedHTTP(t, RequireHybrid, s)
	for i := 0; i < 2; i++ {
		resp, err := c.Get(s.URL)
		require.NoError(t, err)
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		c.CloseIdleConnections()
		require.False(t, resp.TLS.DidResume)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", s.URL, nil)
	_, err := c.Do(req)
	require.ErrorIs(t, err, context.Canceled)
	cfg, _ := transportTLS(RequireHybrid)
	cfg.RootCAs = trust(s)
	_, _, err = dialWebSocket(ctx, "wss"+strings.TrimPrefix(s.URL, "https"), nil, RequireHybrid, "canceled_ws", time.Second, nil, cfg)
	require.ErrorIs(t, err, context.Canceled)
}

func TestDiagnosticsGenerationResumptionAndRedaction(t *testing.T) {
	d := &Diagnostics{}
	first := d.begin("terminal", RequireHybrid)
	cs := tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.X25519MLKEM768}
	d.observed("terminal", first, &cs, true)
	second := d.begin("terminal", Compatible)
	d.disconnected("terminal", first) // Old release cannot erase a newer connection.
	d.observed("terminal", second, &tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.X25519MLKEM768, DidResume: true}, true)
	v := d.Snapshot()[0]
	require.Equal(t, "unknown", v.Protection)
	require.False(t, v.PolicyEnforced)
	b, err := json.Marshal(v)
	require.NoError(t, err)
	require.NotContains(t, string(b), "token")
	require.NotContains(t, string(b), "url")
	for i := 0; i < 100; i++ {
		d.begin(time.Unix(int64(i), 0).String(), Compatible)
	}
	require.Len(t, d.Snapshot(), 64)
	d.failed("terminal", first)
}

func TestTerminalOrigin(t *testing.T) {
	require.NoError(t, ValidateTerminalOrigin("wss://access.test:443/api/terminal/ws?token=fixture", "https://access.test/api"))
	require.Error(t, ValidateTerminalOrigin("wss://other.test/ws", "https://access.test/api"))
	require.Error(t, ValidateTerminalOrigin("ws://access.test/ws", "https://access.test/api"))
	require.Error(t, ValidateTerminalOrigin("wss://access.test:444/ws", "https://access.test/api"))
}

func TestWebSocketErrorsDoNotExposeQueryTokens(t *testing.T) {
	_, _, err := DialWebSocket(context.Background(), "wss://127.0.0.1:1/ws?token=must-not-leak", nil, RequireHybrid, "redaction", time.Second, nil)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "must-not-leak")
	require.NotContains(t, err.Error(), "wss://")
}

func TestWebSocketReconnectKeepsStrictPolicy(t *testing.T) {
	var seen atomic.Int32
	s := fixture(t, tls.X25519, tls.VersionTLS13, func(w http.ResponseWriter, r *http.Request) { seen.Add(1) })
	cfg, err := transportTLS(RequireHybrid)
	require.NoError(t, err)
	cfg.RootCAs = trust(s)
	for i := 0; i < 2; i++ {
		_, _, err = dialWebSocket(context.Background(), "wss"+strings.TrimPrefix(s.URL, "https"), http.Header{"X-API-Key": []string{"secret"}}, RequireHybrid, "reconnect", time.Second, nil, cfg)
		require.Error(t, err)
		v := observation(t, "reconnect")
		require.Equal(t, RequireHybrid, v.Policy)
		require.Equal(t, "failed", v.State)
		require.Empty(t, v.Group)
	}
	require.Zero(t, seen.Load())
}

func TestWebSocketPreservesProxyCallback(t *testing.T) {
	s := fixture(t, tls.X25519MLKEM768, tls.VersionTLS13, func(w http.ResponseWriter, r *http.Request) {
		c, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer c.Close()
		_, _, _ = c.ReadMessage()
	})
	var called atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodConnect, r.Method)
		upstream, err := net.DialTimeout("tcp", r.Host, time.Second)
		if err != nil {
			http.Error(w, "connect failed", http.StatusBadGateway)
			return
		}
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			upstream.Close()
			return
		}
		defer client.Close()
		defer upstream.Close()
		_, _ = client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		go func() { _, _ = io.Copy(upstream, client); upstream.Close() }()
		_, _ = io.Copy(client, upstream)
	}))
	defer proxy.Close()
	proxyURL, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	cfg, _ := transportTLS(RequireHybrid)
	cfg.RootCAs = trust(s)
	c, release, err := dialWebSocket(context.Background(), "wss"+strings.TrimPrefix(s.URL, "https"), nil, RequireHybrid, "proxy", time.Second, func(*http.Request) (*url.URL, error) { called.Add(1); return proxyURL, nil }, cfg)
	require.NoError(t, err)
	c.Close()
	release()
	require.EqualValues(t, 1, called.Load())
}

func TestStrictFailureAuditIsBoundedAndRedacted(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	d := &Diagnostics{}
	for i := 0; i < 3; i++ {
		id := d.begin("terminal", RequireHybrid)
		d.failed("terminal", id)
	}
	path, err := audit.Path()
	require.NoError(t, err)
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, 1, strings.Count(string(raw), "required hybrid cloud connection failed"))
	id := d.begin("terminal", RequireHybrid)
	d.observed("terminal", id, &tls.ConnectionState{Version: tls.VersionTLS13, CurveID: tls.X25519MLKEM768}, true)
	id = d.begin("terminal", RequireHybrid)
	d.failed("terminal", id)
	raw, err = os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, 2, strings.Count(string(raw), "required hybrid cloud connection failed"))
	require.NotContains(t, string(raw), "token=")
	require.NotContains(t, string(raw), "wss://")
}

func TestTerminalDestinationUsesConfiguredOrigin(t *testing.T) {
	destination, err := TerminalWebSocketURL("wss://GATEWAY.test:443/api/terminal/ws?token=fixture", "https://gateway.test/api")
	require.NoError(t, err)
	require.Equal(t, "wss://gateway.test/api/terminal/ws?token=fixture", destination)
	_, err = TerminalWebSocketURL("wss://attacker.test/api/terminal/ws?token=fixture", "https://gateway.test/api")
	require.Error(t, err)
	_, err = TerminalWebSocketURL("wss://user:password@gateway.test/ws", "https://gateway.test/api")
	require.Error(t, err)
}
