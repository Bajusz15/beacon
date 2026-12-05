package deploy

import (
	"beacon/internal/config"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

var githubRepositoryPart = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

type GitHubTag struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
}
type GitHubTagPage struct {
	Tags    []GitHubTag `json:"tags"`
	Page    int         `json:"page"`
	HasMore bool        `json:"has_more"`
}

func GitHubRepository(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "git@github.com:") {
		raw = "https://github.com/" + strings.TrimPrefix(raw, "git@github.com:")
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Hostname(), "github.com") || u.Port() != "" || (u.Scheme != "https" && u.Scheme != "ssh") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("tag selection requires a GitHub repository URL")
	}
	parts := strings.Split(strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/"), "/")
	if len(parts) != 2 {
		return "", errors.New("invalid GitHub repository URL")
	}
	for _, part := range parts {
		if !githubRepositoryPart.MatchString(part) || part == "." || part == ".." {
			return "", errors.New("invalid GitHub repository name")
		}
	}
	return strings.Join(parts, "/"), nil
}
func ValidateTag(tag string) error {
	if tag == "" || len(tag) > 256 || strings.HasPrefix(tag, "-") || strings.HasPrefix(tag, "/") || strings.HasSuffix(tag, "/") || strings.HasSuffix(tag, ".") || strings.Contains(tag, "..") || strings.Contains(tag, "@{") || strings.Contains(tag, "//") {
		return errors.New("invalid Git tag")
	}
	for _, c := range tag {
		if c <= 32 || c == 127 || strings.ContainsRune("~^:?*[\\", c) {
			return errors.New("invalid Git tag")
		}
	}
	for _, part := range strings.Split(tag, "/") {
		if strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return errors.New("invalid Git tag")
		}
	}
	return nil
}
func ListGitHubTags(ctx context.Context, cfg *config.Config, page int) (GitHubTagPage, error) {
	return listGitHubTags(ctx, cfg, page, "https://api.github.com", nil)
}
func listGitHubTags(ctx context.Context, cfg *config.Config, page int, base string, client *http.Client) (GitHubTagPage, error) {
	if page < 1 || page > 100 {
		return GitHubTagPage{}, errors.New("tag page must be between 1 and 100")
	}
	repo, err := GitHubRepository(cfg.RepoURL)
	if err != nil {
		return GitHubTagPage{}, err
	}
	var tags []GitHubTag
	response, err := githubRequest(ctx, cfg, fmt.Sprintf("%s/repos/%s/tags?per_page=100&page=%d", base, repo, page), client, &tags)
	if err != nil {
		return GitHubTagPage{}, err
	}
	if tags == nil {
		tags = []GitHubTag{}
	}
	return GitHubTagPage{Tags: tags, Page: page, HasMore: page < 100 && strings.Contains(response.Header.Get("Link"), `rel="next"`)}, nil
}
func VerifyGitHubTag(ctx context.Context, cfg *config.Config, tag string) error {
	if err := ValidateTag(tag); err != nil {
		return err
	}
	repo, err := GitHubRepository(cfg.RepoURL)
	if err != nil {
		return err
	}
	var ref struct {
		Ref string `json:"ref"`
	}
	_, err = githubRequest(ctx, cfg, "https://api.github.com/repos/"+repo+"/git/ref/tags/"+url.PathEscape(tag), nil, &ref)
	if err != nil {
		return err
	}
	if ref.Ref != "refs/tags/"+tag {
		return errors.New("selected Git tag no longer exists")
	}
	return nil
}
func githubRequest(ctx context.Context, cfg *config.Config, address string, client *http.Client, result any) (*http.Response, error) {
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	}
	token, err := getGitToken(cfg)
	if err != nil {
		return nil, errors.New("could not read the project's GitHub credentials")
	}
	if token == "" {
		if u, e := url.Parse(cfg.RepoURL); e == nil && u.Scheme == "https" && u.User != nil {
			token = u.User.Username()
			if password, ok := u.User.Password(); ok {
				token = password
			}
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errors.New("invalid GitHub request")
	}
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, errors.New("could not reach GitHub; check connectivity and retry")
	}
	defer func() { _ = response.Body.Close() }()
	switch response.StatusCode {
	case http.StatusOK:
	case 401:
		return nil, errors.New("GitHub rejected the project's credentials")
	case 403, 429:
		return nil, errors.New("GitHub denied the request or its rate limit was reached; check the project's Git token")
	case 404:
		return nil, errors.New("GitHub repository or tag was not found; private repositories require an accessible Git token")
	default:
		return nil, fmt.Errorf("GitHub returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 2<<20)).Decode(result); err != nil {
		return nil, errors.New("GitHub returned an invalid response")
	}
	return response, nil
}
