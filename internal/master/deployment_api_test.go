package master

import (
	"beacon/internal/config"
	"beacon/internal/deploy"
	"context"
	"errors"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func deploymentTestServer(t *testing.T) *StatusServer {
	s := setupDashboardAPITest(t)
	paths, err := config.NewBeaconPaths()
	require.NoError(t, err)
	raw, err := os.ReadFile(paths.GetProjectEnvFile("myapp"))
	require.NoError(t, err)
	raw = []byte(strings.ReplaceAll(string(raw), "https://token:super-secret@example.com/repo.git", "https://github.com/owner/myapp.git"))
	require.NoError(t, os.WriteFile(paths.GetProjectEnvFile("myapp"), raw, 0600))
	s.deploymentTagExists = func(_ context.Context, _ *config.Config, tag string) error {
		if tag != "v1" {
			return errors.New("tag not found")
		}
		return nil
	}
	return s
}
func deploymentRequest(body string) *http.Request {
	r := httptest.NewRequest("POST", "http://127.0.0.1:9100/api/projects/myapp/deployments", strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1234"
	r.Header.Set("Origin", "http://127.0.0.1:9100")
	r.Header.Set("X-Beacon-Action", "deploy")
	return r
}
func TestDeploymentRejectsCrossSiteAndInvalidInput(t *testing.T) {
	s := deploymentTestServer(t)
	body := `{"tag":"v1","expected_tag":"v1.2.3","confirmed":true}`
	for _, change := range []func(*http.Request){func(r *http.Request) { r.Header.Set("Origin", "https://evil.test") }, func(r *http.Request) { r.Header.Del("X-Beacon-Action") }, func(r *http.Request) { r.RemoteAddr = "192.168.1.4:1234" }, func(r *http.Request) { r.Host = "evil.test" }, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }} {
		r := deploymentRequest(body)
		change(r)
		w := httptest.NewRecorder()
		s.handleAPIProject(w, r)
		require.Equal(t, 403, w.Code)
	}
	for _, body := range []string{`{"tag":"v1","expected_tag":"v1.2.3"}`, `{"tag":"v1","confirmed":true}`, `{"tag":"--bad","expected_tag":"v1.2.3","confirmed":true}`, `{"tag":"v1","follow_latest":true,"expected_tag":"v1.2.3","confirmed":true}`, body + ` {}`} {
		w := httptest.NewRecorder()
		s.handleAPIProject(w, deploymentRequest(body))
		require.Equal(t, 400, w.Code, w.Body.String())
	}
	w := httptest.NewRecorder()
	s.handleAPIProject(w, deploymentRequest(`{"tag":"v1","expected_tag":"stale","confirmed":true}`))
	require.Equal(t, 409, w.Code)
	w = httptest.NewRecorder()
	s.handleAPIProject(w, deploymentRequest(`{"tag":"missing","expected_tag":"v1.2.3","confirmed":true}`))
	require.Equal(t, 400, w.Code)
}
func TestDeploymentProgressAndDuplicateRejection(t *testing.T) {
	s := deploymentTestServer(t)
	started := make(chan struct{})
	finish := make(chan struct{})
	defer close(finish)
	s.deploymentRun = func(context.Context, string, string, bool) error {
		close(started)
		<-finish
		return errors.New("private error detail")
	}
	body := `{"tag":"v1","expected_tag":"v1.2.3","confirmed":true}`
	w := httptest.NewRecorder()
	s.handleAPIProject(w, deploymentRequest(body))
	require.Equal(t, 202, w.Code, w.Body.String())
	<-started
	w = httptest.NewRecorder()
	s.handleAPIProject(w, deploymentRequest(body))
	require.Equal(t, 409, w.Code)
	w = httptest.NewRecorder()
	s.handleAPIProject(w, httptest.NewRequest("GET", "/api/projects/myapp/deployments", nil))
	require.Contains(t, w.Body.String(), `"status":"running"`)
	finish <- struct{}{}
	require.Eventually(t, func() bool { return s.currentDeployment("myapp").Status == "failed" }, time.Second, 5*time.Millisecond)
	w = httptest.NewRecorder()
	s.handleAPIProject(w, httptest.NewRequest("GET", "/api/projects/myapp/deployments", nil))
	require.Contains(t, w.Body.String(), `"status":"failed"`)
	require.NotContains(t, w.Body.String(), "private error")
}
func TestTagPaginationDoesNotExposeCredentials(t *testing.T) {
	s := deploymentTestServer(t)
	s.deploymentTags = func(_ context.Context, cfg *config.Config, page int) (deploy.GitHubTagPage, error) {
		require.Equal(t, "should-not-appear", cfg.GitToken)
		return deploy.GitHubTagPage{Tags: []deploy.GitHubTag{{Name: "v1"}}, Page: page}, nil
	}
	w := httptest.NewRecorder()
	s.handleAPIProject(w, httptest.NewRequest("GET", "/api/projects/myapp/tags?page=2", nil))
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"page":2`)
	require.NotContains(t, w.Body.String(), "should-not-appear")
}
