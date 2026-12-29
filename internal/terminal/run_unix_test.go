//go:build unix

package terminal

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestSessionReadIdleTimeoutAndCleanup(t *testing.T) {
	for _, refresh := range []bool{false, true} {
		name := "quiet_session_expires"
		if refresh {
			name = "incoming_activity_refreshes_deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv("SHELL", "/bin/sh")
			t.Setenv("HOME", t.TempDir())
			connected := make(chan *websocket.Conn, 1)
			upgrader := websocket.Upgrader{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					return
				}
				connected <- conn
			}))
			defer server.Close()
			const idle = 500 * time.Millisecond
			done := make(chan error, 1)
			go func() {
				done <- runSession(RunConfig{WSURL: "ws" + strings.TrimPrefix(server.URL, "http"), APIKey: "test-key"}, idle)
			}()
			var conn *websocket.Conn
			select {
			case conn = <-connected:
			case err := <-done:
				t.Fatalf("session failed before connecting: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("session did not connect")
			}
			t.Cleanup(func() {
				_ = conn.Close()
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("session did not release its relay workers")
				}
			})
			// Drain PTY output so it cannot make the write side time out first.
			disconnected := make(chan struct{})
			go func() {
				defer close(disconnected)
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			}()
			if refresh {
				for range 4 {
					select {
					case err := <-done:
						done <- err
						t.Fatalf("session expired despite activity: %v", err)
					case <-disconnected:
						t.Fatal("connection closed despite activity")
					case <-time.After(idle / 2):
					}
					if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"resize","cols":80,"rows":24}`)); err != nil {
						t.Fatal(err)
					}
				}
			}
			select {
			case err := <-done:
				done <- err // Leave completion available for cleanup too.
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("idle session did not terminate both relay loops")
			}
			select {
			case <-disconnected:
			case <-time.After(time.Second):
				t.Fatal("timed-out session left its WebSocket open")
			}
		})
	}
}
