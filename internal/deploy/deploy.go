package deploy

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"beacon/internal/config"
	"beacon/internal/keys"
	"beacon/internal/state"
	"beacon/internal/util"
)

var gitRefRe = regexp.MustCompile(`^[a-zA-Z0-9/_.\-]+$`)

func CheckForNewTag(cfg *config.Config, status *state.Status) {
	// Determine deployment type (default to "git" for backward compatibility)
	deploymentType := cfg.DeploymentType
	if deploymentType == "" {
		deploymentType = "git"
	}

	switch deploymentType {
	case "docker":
		CheckForNewImageTag(cfg, status)
	case "git":
		fallthrough
	default:
		CheckForNewGitTag(cfg, status)
	}
}

func CheckForNewGitTag(cfg *config.Config, status *state.Status) {
	unlock, err := lockDeployment(cfg)
	if err != nil {
		logger.Infof("Skipping deploy check: %v", err)
		return
	}
	defer unlock()
	if err := status.Load(); err != nil && !os.IsNotExist(err) {
		logger.Infof("Cannot read deploy state: %v", err)
		return
	}
	if pin := status.Pinned(); pin != "" {
		current, _ := status.Get()
		if current != pin {
			if err := deployGitUnlocked(cfg, pin, status, nil); err != nil {
				logger.Infof("Pinned deploy failed: %v", err)
			}
		}
		return
	}
	// Get Git token from key manager if token name is specified
	gitToken, err := getGitToken(cfg)
	if err != nil {
		logger.Infof("Failed to get Git token: %v", err)
		return
	}

	// Set up Git authentication
	setupGitAuth(cfg, gitToken)

	lastTag, _ := status.Get()

	// Check if we need to do initial deployment
	shouldDeploy := false
	if stat, err := os.Stat(cfg.LocalPath); os.IsNotExist(err) {
		logger.Infof("Local path does not exist. Cloning repository...")
		shouldDeploy = true
	} else if err == nil && stat.IsDir() {
		entries, _ := os.ReadDir(cfg.LocalPath)
		if len(entries) == 0 {
			logger.Infof("Local path is empty. Cloning repository...")
			shouldDeploy = true
		}
	}

	if shouldDeploy {
		latestTag := LatestGitTag(cfg)
		if latestTag == "" {
			logger.Infof("No Git tags found. Falling back to default branch for initial deployment...")
		}
		err := deployGitUnlocked(cfg, latestTag, status, nil)
		if err != nil {
			logger.Infof("Error during initial deployment: %v\n", err)
			return
		}
		logger.Infof("Repository cloned to %s.\n", cfg.LocalPath)
		return
	}

	// For existing repos, fetch latest tags and check for updates
	latestTag := getLatestTagFromRepo(cfg)
	if latestTag == "" || latestTag == lastTag {
		return
	}

	logger.Infof("New tag found: %s (prev: %s)\n", latestTag, lastTag)
	if err := deployGitUnlocked(cfg, latestTag, status, nil); err != nil {
		logger.Infof("Error deploying: %v\n", err)
	}
}

func Deploy(cfg *config.Config, tag string, status *state.Status) error {
	unlock, err := lockDeployment(cfg)
	if err != nil {
		return err
	}
	defer unlock()
	return deployGitUnlocked(cfg, tag, status, nil)
}
func DeployPinned(cfg *config.Config, tag string, status *state.Status) error {
	if err := ValidateTag(tag); err != nil {
		return err
	}
	unlock, err := lockDeployment(cfg)
	if err != nil {
		return err
	}
	defer unlock()
	return deployGitUnlocked(cfg, tag, status, &tag)
}
func FollowLatest(cfg *config.Config, status *state.Status) error {
	unlock, err := lockDeployment(cfg)
	if err != nil {
		return err
	}
	defer unlock()
	page, err := ListGitHubTags(context.Background(), cfg, 1)
	if err != nil {
		return err
	}
	tag := ""
	if len(page.Tags) > 0 {
		tag = LatestGitTag(cfg)
		if tag == "" {
			return fmt.Errorf("could not resolve latest Git tag")
		}
	}
	unpinned := ""
	return deployGitUnlocked(cfg, tag, status, &unpinned)
}
func deployGitUnlocked(cfg *config.Config, tag string, status *state.Status, pin *string) error {
	gitToken, err := getGitToken(cfg)
	if err != nil {
		return err
	}
	setupGitAuth(cfg, gitToken)
	if tag == "" {
		logger.Infof("Deploying default branch...\n")
	} else {
		logger.Infof("Deploying tag %s...\n", tag)
	}

	parentDir := filepath.Dir(cfg.LocalPath)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		logger.Infof("Error creating parent directory %s: %v\n", parentDir, err)
		return err
	}

	staged, err := os.MkdirTemp(parentDir, ".beacon-stage-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staged) }()
	if err := os.Chmod(staged, 0755); err != nil {
		return err
	}
	repoURL := authenticatedRepoURL(cfg.RepoURL, gitToken)

	// Clone the repository
	// Set working directory to parentDir to avoid "Unable to read current working directory" errors
	var cloneCmd *exec.Cmd
	var stderr strings.Builder
	if tag == "" {
		// Clone default branch
		cloneCmd = exec.Command("git", "clone", repoURL, staged)
	} else {
		// Clone specific tag
		cloneCmd = exec.Command("git", "clone", "--branch", tag, repoURL, staged)
	}
	cloneCmd.Dir = parentDir // Set working directory to parent to avoid CWD issues
	cloneCmd.Stderr = &stderr

	if err := cloneCmd.Run(); err != nil {
		errOutput := stderr.String()
		logger.Infof("Error cloning repository: %v\n", err)
		logger.Infof("Git error output: %s\n", errOutput)
		if isGitAuthFailure(errOutput) {
			authErr := &AuthError{Type: "git", Message: strings.TrimSpace(errOutput)}
			sd := stateBaseDir()
			pid := filepath.Base(cfg.LocalPath)
			_ = RecordCredentialError(sd, pid, authErr)
			return authErr
		}
		return err
	}
	// A branch can share a tag's name. Resolve the exact tag before running code.
	if tag != "" {
		checkout := exec.Command("git", "checkout", "--detach", "refs/tags/"+tag)
		checkout.Dir = staged
		if err := checkout.Run(); err != nil {
			return fmt.Errorf("check out selected tag: %w", err)
		}
	}
	// Successful clone — clear credential errors
	ClearCredentialErrors(stateBaseDir(), filepath.Base(cfg.LocalPath))

	rollback, commit, err := swapCheckout(staged, cfg.LocalPath)
	if err != nil {
		return err
	}
	defer rollback()

	// Execute deploy command if specified
	if cfg.DeployCommand != "" {
		logger.Infof("Executing deploy command: %s\n", cfg.DeployCommand)

		env, err := CommandEnv(cfg)
		if err != nil {
			return err
		}

		// Execute the command - set working directory to avoid CWD issues
		cmd := exec.Command("sh", "-c", cfg.DeployCommand)
		cmd.Dir = cfg.LocalPath // Set working directory to project directory
		cmd.Env = env
		stdout, stderr, closeLog := deployCommandOutput(cfg, cfg.DeployCommand)
		defer closeLog()
		cmd.Stdout = stdout
		cmd.Stderr = stderr

		if err := cmd.Run(); err != nil {
			logger.Infof("Deploy command failed: %v\n", err)
			return err
		}

		logger.Infof("Deploy command completed successfully\n")
	}

	// Store the tag (or "default" for default branch)
	tagToStore := tag
	if tag == "" {
		tagToStore = "default"
	}
	if err := status.RecordDeployment(tagToStore, time.Now(), pin); err != nil {
		return fmt.Errorf("persist deployment state: %w", err)
	}
	commit()

	if tag == "" {
		logger.Infof("Deployment of default branch complete.\n")
	} else {
		logger.Infof("Deployment of tag %s complete.\n", tag)
	}
	return nil
}

// DeployBranch checks out the given branch and runs the deploy command.
// The stored status marker is the commit SHA so callers can tell exactly what was deployed.
func DeployBranch(cfg *config.Config, branch string, status *state.Status) error {
	return DeployRef(cfg, branch, status)
}

// DeployRef stages and checks out a tag, branch, or commit before replacing the
// current source. Failed checkouts and deploy commands preserve the previous source.
func DeployRef(cfg *config.Config, ref string, status *state.Status) error {
	if err := validateGitRef(ref); err != nil {
		return err
	}
	unlock, err := lockDeployment(cfg)
	if err != nil {
		return err
	}
	defer unlock()
	gitToken, err := getGitToken(cfg)
	if err != nil {
		return err
	}
	setupGitAuth(cfg, gitToken)

	logger.Infof("Deploying ref %s...\n", ref)

	parentDir := filepath.Dir(cfg.LocalPath)
	if err := os.MkdirAll(parentDir, 0755); err != nil {
		return fmt.Errorf("create parent dir: %w", err)
	}

	staged, err := os.MkdirTemp(parentDir, ".beacon-stage-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(staged) }()
	if err := os.Chmod(staged, 0755); err != nil {
		return err
	}

	repoURL := authenticatedRepoURL(cfg.RepoURL, gitToken)

	var stderr strings.Builder
	cloneCmd := exec.Command("git", "clone", repoURL, staged)
	cloneCmd.Dir = parentDir
	cloneCmd.Stderr = &stderr
	if err := cloneCmd.Run(); err != nil {
		errOutput := stderr.String()
		logger.Infof("Git error: %s\n", errOutput)
		if isGitAuthFailure(errOutput) {
			authErr := &AuthError{Type: "git", Message: strings.TrimSpace(errOutput)}
			_ = RecordCredentialError(stateBaseDir(), filepath.Base(cfg.LocalPath), authErr)
			return authErr
		}
		return fmt.Errorf("git clone for ref %s: %w", ref, err)
	}
	ClearCredentialErrors(stateBaseDir(), filepath.Base(cfg.LocalPath))

	checkoutCmd := exec.Command("git", "-C", staged, "checkout", "--detach", ref)
	stderr.Reset()
	checkoutCmd.Stderr = &stderr
	if err := checkoutCmd.Run(); err != nil {
		return fmt.Errorf("git checkout ref %s: %w: %s", ref, err, strings.TrimSpace(stderr.String()))
	}

	shaOut, _ := exec.Command("git", "-C", staged, "rev-parse", "HEAD").Output()
	commitSHA := strings.TrimSpace(string(shaOut))
	if commitSHA == "" {
		commitSHA = ref
	}

	rollback, commit, err := swapCheckout(staged, cfg.LocalPath)
	if err != nil {
		return err
	}
	defer rollback()

	if cfg.DeployCommand != "" {
		logger.Infof("Executing deploy command: %s\n", cfg.DeployCommand)
		env, err := CommandEnv(cfg)
		if err != nil {
			return err
		}
		cmd := exec.Command("sh", "-c", cfg.DeployCommand)
		cmd.Dir = cfg.LocalPath
		cmd.Env = env
		stdout, stderr, closeLog := deployCommandOutput(cfg, cfg.DeployCommand)
		defer closeLog()
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("deploy command: %w", err)
		}
		logger.Infof("Deploy command completed successfully\n")
	}

	short := commitSHA
	if len(short) > 7 {
		short = short[:7]
	}
	commit()
	status.Set(commitSHA, time.Now())
	logger.Infof("Ref %s deployed at %s\n", ref, short)
	return nil
}

func validateGitRef(ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return fmt.Errorf("git ref cannot be empty")
	}
	if len(ref) > 256 {
		return fmt.Errorf("git ref too long")
	}
	if strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") {
		return fmt.Errorf("git ref contains invalid syntax: %q", ref)
	}
	if !gitRefRe.MatchString(ref) {
		return fmt.Errorf("git ref contains invalid characters: %q", ref)
	}
	return nil
}

func getLatestTagFromRepo(cfg *config.Config) string {
	// Check if repository exists
	if _, err := os.Stat(cfg.LocalPath); os.IsNotExist(err) {
		logger.Infof("Repository path does not exist: %s\n", cfg.LocalPath)
		return ""
	}

	// Fetch latest tags - set working directory to avoid CWD issues
	fetchCmd := exec.Command("git", "fetch", "--tags")
	fetchCmd.Dir = cfg.LocalPath
	if err := fetchCmd.Run(); err != nil {
		logger.Infof("Error fetching tags: %v\n", err)
		return ""
	}

	// Get the latest tag - set working directory to avoid CWD issues
	forEachCmd := exec.Command("sh", "-c", "git for-each-ref --sort=-creatordate --format='%(refname:short)' refs/tags | head -n 1")
	forEachCmd.Dir = cfg.LocalPath
	output, err := forEachCmd.Output()
	if err != nil {
		logger.Infof("Error getting latest tag: %v\n", err)
		return ""
	}

	return strings.TrimSpace(string(output))
}

// LatestGitTag returns the newest Git tag visible for cfg.RepoURL.
// It prefers an existing local checkout so fetch credentials/remotes behave as configured,
// then falls back to ls-remote for first deployments where LocalPath does not exist yet.
func LatestGitTag(cfg *config.Config) string {
	gitToken, err := getGitToken(cfg)
	if err != nil {
		logger.Infof("No Git token configured; trying Git operations without a token: %v\n", err)
	}
	setupGitAuth(cfg, gitToken)

	if st, err := os.Stat(cfg.LocalPath); err == nil && st.IsDir() {
		entries, _ := os.ReadDir(cfg.LocalPath)
		if len(entries) > 0 {
			if tag := getLatestTagFromRepo(cfg); tag != "" {
				return tag
			}
		}
	}

	return getLatestTagFromRemote(cfg, gitToken)
}

func getLatestTagFromRemote(cfg *config.Config, gitToken string) string {
	repoURL := authenticatedRepoURL(cfg.RepoURL, gitToken)
	cmd := exec.Command("git", "ls-remote", "--tags", "--sort=-creatordate", repoURL)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		errOutput := stderr.String()
		logger.Infof("Error listing remote tags: %v\n", err)
		if isGitAuthFailure(errOutput) {
			stateDir := stateBaseDir()
			projectID := filepath.Base(cfg.LocalPath)
			_ = RecordCredentialError(stateDir, projectID, &AuthError{Type: "git", Message: strings.TrimSpace(errOutput)})
		}
		return ""
	}
	// Successful git operation — clear any prior credential errors
	stateDir := stateBaseDir()
	projectID := filepath.Base(cfg.LocalPath)
	ClearCredentialErrors(stateDir, projectID)

	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasSuffix(line, "^{}") {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}
		ref := strings.TrimPrefix(parts[1], "refs/tags/")
		if ref != "" {
			return ref
		}
	}
	return ""
}

func authenticatedRepoURL(repoURL, gitToken string) string {
	if gitToken != "" && strings.HasPrefix(repoURL, "https://") {
		return "https://" + gitToken + "@" + strings.TrimPrefix(repoURL, "https://")
	}
	return repoURL
}

// getGitToken retrieves the Git token from config or key manager
func getGitToken(cfg *config.Config) (string, error) {
	// If token is directly specified in config, use it
	if cfg.GitToken != "" {
		return cfg.GitToken, nil
	}

	// If token_name is specified, get it from key manager
	if cfg.GitTokenName != "" {
		configDir := getConfigDir()
		keyManager, err := keys.NewKeyManager(configDir)
		if err != nil {
			return "", fmt.Errorf("failed to initialize key manager: %w", err)
		}

		storedKey, err := keyManager.GetKey(cfg.GitTokenName)
		if err != nil {
			return "", fmt.Errorf("failed to get Git token '%s': %w", cfg.GitTokenName, err)
		}

		return storedKey.Key, nil
	}

	return "", nil
}

// setupGitAuth configures Git authentication based on the provided token
func setupGitAuth(cfg *config.Config, gitToken string) {
	// Set up SSH key if provided
	if cfg.SSHKeyPath != "" {
		util.LogError(os.Setenv("GIT_SSH_COMMAND", "ssh -i "+cfg.SSHKeyPath+" -o IdentitiesOnly=yes -o StrictHostKeyChecking=no"), "set up SSH key")
		return
	}

	// Set up Git token authentication
	if gitToken != "" {
		// Configure Git to use the token for HTTPS authentication
		util.LogError(os.Setenv("GIT_ASKPASS", "echo"), "set up Git token authentication")
		util.LogError(os.Setenv("GIT_USERNAME", "token"), "set up Git token authentication")
		util.LogError(os.Setenv("GIT_PASSWORD", gitToken), "set up Git token authentication")

		// For GitHub, GitLab, etc., we need to modify the URL to include the token
		if strings.Contains(cfg.RepoURL, "github.com") {
			// GitHub: https://token@github.com/user/repo.git
			modifiedURL := strings.Replace(cfg.RepoURL, "https://", fmt.Sprintf("https://%s@", gitToken), 1)
			util.LogError(os.Setenv("BEACON_REPO_URL", modifiedURL), "set up github repository URL")
		} else if strings.Contains(cfg.RepoURL, "gitlab.com") {
			// GitLab: https://oauth2:token@gitlab.com/user/repo.git
			modifiedURL := strings.Replace(cfg.RepoURL, "https://", fmt.Sprintf("https://oauth2:%s@", gitToken), 1)
			util.LogError(os.Setenv("BEACON_REPO_URL", modifiedURL), "set up gitlab repository URL")
		}
	}
}

// getConfigDir returns the beacon configuration directory
func getConfigDir() string {
	base, err := config.BeaconHomeDir()
	if err != nil {
		return ".beacon"
	}
	return base
}

func stateBaseDir() string {
	base, err := config.BeaconHomeDir()
	if err != nil {
		return filepath.Join(os.Getenv("HOME"), ".beacon", "state")
	}
	return filepath.Join(base, "state")
}

// swapCheckout retains the previous checkout until the configured command succeeds.
func swapCheckout(staged, target string) (func(), func(), error) {
	backup := ""
	if _, err := os.Lstat(target); err == nil {
		backup, err = os.MkdirTemp(filepath.Dir(target), ".beacon-previous-")
		if err != nil {
			return nil, nil, err
		}
		if err := os.Remove(backup); err != nil {
			return nil, nil, err
		}
		if err := os.Rename(target, backup); err != nil {
			return nil, nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, nil, err
	}
	committed := false
	rollback := func() {
		if !committed {
			_ = os.RemoveAll(target)
			if backup != "" {
				if err := os.Rename(backup, target); err != nil {
					logger.Infof("Could not restore checkout from %s: %v", backup, err)
				}
			}
		} else if backup != "" {
			_ = os.RemoveAll(backup)
		}
	}
	if err := os.Rename(staged, target); err != nil {
		rollback()
		return nil, nil, err
	}
	return rollback, func() { committed = true }, nil
}
