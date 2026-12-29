package master

import (
	"beacon/internal/cloud"
	"encoding/json"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestStatusIncludesFreshLocalTransportObservation(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer fixture.Close()
	client, err := cloud.NewHTTPClient(cloud.Compatible, "status_fixture", time.Second)
	require.NoError(t, err)
	defer client.CloseIdleConnections()
	resp, err := client.Get(fixture.URL)
	require.NoError(t, err)
	resp.Body.Close()
	// No cache Refresh is needed to see current transport evidence.
	server := NewStatusServer(&StatusCache{}, 9100)
	recorder := httptest.NewRecorder()
	server.handleAPIStatus(recorder, httptest.NewRequest("GET", "/api/status", nil))
	var snapshot StatusSnapshot
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &snapshot))
	for _, v := range snapshot.CloudTransport {
		if v.Channel == "status_fixture" {
			require.Equal(t, "observed", v.State)
			require.Equal(t, "no_tls", v.Protection)
			require.Equal(t, "agent_to_gateway", v.Leg)
			require.NotNil(t, v.ObservedAt)
			return
		}
	}
	t.Fatal("transport observation missing from local status")
}
