package deploy

import (
	"beacon/internal/config"
	"context"
	"fmt"
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGitHubRepositoryAndTagValidation(t *testing.T) {
	for _, raw := range []string{"https://github.com/owner/repo.git", "git@github.com:owner/repo.git", "ssh://git@github.com/owner/repo.git", "https://token:secret@github.com/owner/repo"} {
		repo, err := GitHubRepository(raw)
		require.NoError(t, err)
		require.Equal(t, "owner/repo", repo)
	}
	for _, raw := range []string{"https://github.com.evil.test/owner/repo", "http://github.com/owner/repo", "https://github.com/owner/repo?token=secret", "https://github.com/../repo", "https://github.com/owner/repo/tree/main"} {
		_, err := GitHubRepository(raw)
		require.Error(t, err)
	}
	for _, tag := range []string{"v1.2.3", "release/v2-beta.1"} {
		require.NoError(t, ValidateTag(tag))
	}
	for _, tag := range []string{"", "--upload-pack=bad", "../main", "v1\nnext", "v1~1", "tag.lock", "refs/.hidden", "v1@{1}"} {
		require.Error(t, ValidateTag(tag))
	}
}
func TestGitHubTagsUseCredentialsAndPagination(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/repos/owner/repo/tags", r.URL.Path)
		require.Equal(t, "2", r.URL.Query().Get("page"))
		require.Equal(t, "Bearer private-test-token", r.Header.Get("Authorization"))
		w.Header().Set("Link", `<https://api.github.com/repos/owner/repo/tags?page=3>; rel="next"`)
		_, _ = fmt.Fprint(w, `[{"name":"v1","commit":{"sha":"sha"}}]`)
	}))
	defer server.Close()
	page, err := listGitHubTags(context.Background(), &config.Config{RepoURL: "https://github.com/owner/repo.git", GitToken: "private-test-token"}, 2, server.URL, server.Client())
	require.NoError(t, err)
	require.True(t, page.HasMore)
	require.Equal(t, 2, page.Page)
	require.Equal(t, "v1", page.Tags[0].Name)
}
func TestGitHubFailureDoesNotExposeResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(401)
		_, _ = fmt.Fprint(w, "sensitive-token")
	}))
	defer server.Close()
	_, err := listGitHubTags(context.Background(), &config.Config{RepoURL: "https://github.com/owner/repo"}, 1, server.URL, server.Client())
	require.Error(t, err)
	require.NotContains(t, err.Error(), "sensitive-token")
}
