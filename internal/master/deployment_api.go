package master

import (
	"beacon/internal/audit"
	"beacon/internal/config"
	"beacon/internal/deploy"
	"beacon/internal/util"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type deploymentOperation struct {
	Project      string     `json:"project"`
	Tag          string     `json:"tag,omitempty"`
	FollowLatest bool       `json:"follow_latest"`
	Status       string     `json:"status"`
	StartedAt    time.Time  `json:"started_at"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	Message      string     `json:"message,omitempty"`
}

func (s *StatusServer) currentDeployment(name string) *deploymentOperation {
	s.deploymentMu.Lock()
	defer s.deploymentMu.Unlock()
	if operation := s.deploymentJobs[name]; operation != nil {
		copy := *operation
		return &copy
	}
	return nil
}
func (s *StatusServer) deploymentConfig(name string) (*config.Config, error) {
	paths, err := config.NewBeaconPaths()
	if err != nil {
		return nil, err
	}
	if !paths.ProjectExists(name) {
		return nil, fmt.Errorf("project %q not found", name)
	}
	values, err := readProjectEnv(paths.GetProjectEnvFile(name))
	if err != nil {
		return nil, errors.New("project configuration could not be read")
	}
	if secure := values["BEACON_SECURE_ENV_PATH"]; secure != "" {
		base := util.EnvSliceToMap(os.Environ())
		for key, value := range values {
			base[key] = value
		}
		secrets, err := util.ReadEnvFileMap(secure, base)
		if err != nil && !os.IsNotExist(err) {
			return nil, errors.New("project secure configuration could not be read")
		}
		for key, value := range secrets {
			values[key] = value
		}
	}
	if kind := values["BEACON_DEPLOYMENT_TYPE"]; kind != "" && kind != "git" {
		return nil, errors.New("tag deployment requires a Git project")
	}
	return &config.Config{ProjectName: name, RepoURL: values["BEACON_REPO_URL"], GitToken: values["BEACON_GIT_TOKEN"], GitTokenName: values["BEACON_GIT_TOKEN_NAME"]}, nil
}
func (s *StatusServer) handleProjectTags(w http.ResponseWriter, r *http.Request, name string) {
	cfg, err := s.deploymentConfig(name)
	if err != nil {
		writeAPIError(w, 400, err)
		return
	}
	page := 1
	if raw := r.URL.Query().Get("page"); raw != "" {
		page, err = strconv.Atoi(raw)
		if err != nil || page < 1 || page > 100 {
			writeAPIError(w, 400, errors.New("invalid tag page"))
			return
		}
	}
	list := s.deploymentTags
	if list == nil {
		list = deploy.ListGitHubTags
	}
	result, err := list(r.Context(), cfg, page)
	if err != nil {
		writeAPIError(w, 502, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	util.WriteJSON(w, 200, result)
}
func allowProjectMutation(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return false
	}
	if r.Header.Get("X-Beacon-Action") != "deploy" {
		return false
	}
	host = r.Host
	if h, _, e := net.SplitHostPort(host); e == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	ip = net.ParseIP(host)
	if !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, e := url.Parse(origin)
		if e != nil || !strings.EqualFold(u.Host, r.Host) || (u.Scheme != "http" && u.Scheme != "https") {
			return false
		}
	}
	return true
}
func (s *StatusServer) handleProjectDeploy(w http.ResponseWriter, r *http.Request, name string) {
	if !allowProjectMutation(r) {
		writeAPIError(w, 403, errors.New("deployment actions require the loopback dashboard and a same-origin request"))
		return
	}
	var request struct {
		Tag          string  `json:"tag"`
		FollowLatest bool    `json:"follow_latest"`
		ExpectedTag  *string `json:"expected_tag"`
		Confirmed    bool    `json:"confirmed"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		writeAPIError(w, 400, errors.New("invalid deployment request"))
		return
	}
	if !request.Confirmed || request.ExpectedTag == nil || (request.Tag != "") == request.FollowLatest {
		writeAPIError(w, 400, errors.New("confirm exactly one tag or follow-latest action and provide the current tag"))
		return
	}
	if request.Tag != "" {
		if err := deploy.ValidateTag(request.Tag); err != nil {
			writeAPIError(w, 400, err)
			return
		}
	}
	cfg, err := s.deploymentConfig(name)
	if err != nil {
		writeAPIError(w, 400, err)
		return
	}
	if _, err := deploy.GitHubRepository(cfg.RepoURL); err != nil {
		writeAPIError(w, 400, err)
		return
	}
	project, _, err := s.loadDashboardProject(name)
	if err != nil {
		writeAPIError(w, 404, errors.New("project not found"))
		return
	}
	if project.LastDeploy.LastTag != *request.ExpectedTag {
		writeAPIError(w, 409, errors.New("deployed version changed; refresh before deploying"))
		return
	}
	if request.Tag != "" {
		verify := s.deploymentTagExists
		if verify == nil {
			verify = deploy.VerifyGitHubTag
		}
		if err := verify(r.Context(), cfg, request.Tag); err != nil {
			writeAPIError(w, 400, err)
			return
		}
	}
	s.deploymentMu.Lock()
	if previous := s.deploymentJobs[name]; previous != nil && previous.Status == "running" {
		s.deploymentMu.Unlock()
		writeAPIError(w, 409, errors.New("a deployment is already running"))
		return
	}
	if s.deploymentJobs == nil {
		s.deploymentJobs = make(map[string]*deploymentOperation)
	}
	operation := &deploymentOperation{Project: name, Tag: request.Tag, FollowLatest: request.FollowLatest, Status: "running", StartedAt: time.Now().UTC()}
	s.deploymentJobs[name] = operation
	result := *operation
	s.deploymentMu.Unlock()
	audit.Log(audit.Event{Action: "deploy_requested", Source: "local_dashboard", Project: name, Status: "started", Payload: map[string]any{"tag": request.Tag, "follow_latest": request.FollowLatest}})
	go s.performDeployment(name, request.Tag, request.FollowLatest)
	util.WriteJSON(w, 202, result)
}
func (s *StatusServer) performDeployment(name, tag string, follow bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	run := s.deploymentRun
	if run == nil {
		run = runLocalDeployment
	}
	err := run(ctx, name, tag, follow)
	status, message := "succeeded", "Deployment completed."
	if err != nil {
		status = "failed"
		message = "Deployment failed. Check the deployment log and local agent logs."
		logger.Infof("Dashboard deploy for %s failed: %v", name, err)
	}
	finished := time.Now().UTC()
	s.deploymentMu.Lock()
	operation := s.deploymentJobs[name]
	operation.Status = status
	operation.Message = message
	operation.FinishedAt = &finished
	s.deploymentMu.Unlock()
	auditStatus := "executed"
	if err != nil {
		auditStatus = "failed"
	}
	audit.Log(audit.Event{Action: "deploy_completed", Source: "local_dashboard", Project: name, Status: auditStatus, Detail: message, Payload: map[string]any{"tag": tag}})
}
func runLocalDeployment(ctx context.Context, name, tag string, follow bool) error {
	if err := validateProjectParam(name); err != nil {
		return err
	}
	if !follow {
		if err := deploy.ValidateTag(tag); err != nil {
			return err
		}
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	paths, err := config.NewBeaconPaths()
	if err != nil {
		return err
	}
	dir := paths.GetProjectLogsDir(name)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, "deploy-operation.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	args := []string{"projects", "redeploy", name}
	if follow {
		args = append(args, "--follow-latest")
	} else {
		args = append(args, "--tag", tag)
	}
	command := exec.CommandContext(ctx, binary, args...) // #nosec G702 -- executes this Beacon binary with validated arguments, without a shell.
	command.Stdout = file
	command.Stderr = file
	prepareDeploymentProcess(command)
	return command.Run()
}
