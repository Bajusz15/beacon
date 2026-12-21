package bootstrap

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"beacon/internal/config"
	"beacon/internal/identity"
	"beacon/internal/master"
	"beacon/internal/projects"
	"beacon/internal/util"

	"github.com/spf13/cobra"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

// DockerImageBootstrapConfig holds bootstrap configuration for a single Docker image
type DockerImageBootstrapConfig struct {
	Image              string   `yaml:"image"`
	Registry           string   `yaml:"registry"`
	Username           string   `yaml:"username"`
	Password           string   `yaml:"password"`
	Token              string   `yaml:"token"`
	DeployCommand      string   `yaml:"deploy_command"`
	DockerComposeFiles []string `yaml:"docker_compose_files"` // Array of compose files
}

// BootstrapConfig holds configuration for bootstrapping a new Beacon project
type BootstrapConfig struct {
	ProjectName    string `yaml:"project_name"`
	ProjectEnv     string `yaml:"project_env,omitempty"`
	DeploymentType string `yaml:"deployment_type"` // "git" or "docker"

	// Git repository configuration
	RepoURL    string `yaml:"repo_url"`
	SSHKeyPath string `yaml:"ssh_key_path"`
	GitToken   string `yaml:"git_token"`

	// Docker registry configuration (array of images)
	DockerImages []DockerImageBootstrapConfig `yaml:"docker_images"`

	// Common configuration
	LocalPath        string `yaml:"local_path"`
	DeployCommand    string `yaml:"deploy_command"`
	PollInterval     string `yaml:"poll_interval"`
	Port             string `yaml:"port"`
	SecureEnvPath    string `yaml:"secure_env_path"`
	User             string `yaml:"user"`
	WorkingDir       string `yaml:"working_dir"`
	UseSystemService bool   `yaml:"use_system_service"` // Deprecated; bootstrap installs no units.
	StartDeployment  *bool  `yaml:"start_deployment,omitempty"`

	// Machine-wide master agent (~/.beacon/config.yaml). Written on first bootstrap if missing.
	CloudReportingEnabled *bool `yaml:"cloud_reporting_enabled,omitempty"`
}

// BootstrapManager manages the bootstrap process using unified configuration
type BootstrapManager struct {
	paths         *config.BeaconPaths
	masterRunning func() bool
	startMaster   func() error
}

// NewBootstrapManager prepares project registration. The legacy scope argument is
// retained for callers, but bootstrap never creates a systemd unit.
func NewBootstrapManager(_ bool) (*BootstrapManager, error) {
	paths, err := config.NewBeaconPaths()
	if err != nil {
		return nil, fmt.Errorf("failed to initialize paths: %w", err)
	}
	return &BootstrapManager{
		paths:         paths,
		masterRunning: func() bool { return master.RunningInstancePID() > 0 },
		startMaster: func() error {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, resolveBeaconExecutable(), "start")
			command.Stdout, command.Stderr = os.Stdout, os.Stderr
			return command.Run()
		},
	}, nil
}

// BootstrapProject bootstraps a new Beacon project
func (bm *BootstrapManager) BootstrapProject(projectName string, skipSystemd bool) error {
	// Validate project name
	if err := bm.paths.ValidateProjectName(projectName); err != nil {
		return fmt.Errorf("invalid project name: %v", err)
	}

	// Check if project already exists
	if bm.paths.ProjectExists(projectName) {
		return fmt.Errorf("project '%s' already exists", projectName)
	}

	// Ensure all directories exist
	if err := bm.paths.EnsureDirectories(); err != nil {
		return fmt.Errorf("failed to create directories: %v", err)
	}

	if err := bm.ensureGlobalCloudSettings(true, nil); err != nil {
		fmt.Printf("Warning: global cloud settings: %v\n", err)
	}

	// Create project structure
	if err := bm.paths.CreateProjectStructure(projectName); err != nil {
		return fmt.Errorf("failed to create project structure: %v", err)
	}

	// Collect configuration (needed for inventory location)
	config, err := bm.collectConfiguration(projectName)
	if err != nil {
		return fmt.Errorf("failed to collect configuration: %v", err)
	}

	// Create environment file
	if err := bm.createEnvironmentFile(config); err != nil {
		return fmt.Errorf("failed to create environment file: %v", err)
	}

	// Create Docker deployment configs if needed
	if config.DeploymentType == "docker" {
		if len(config.DockerImages) > 0 {
			if err := bm.createDockerImagesConfig(config); err != nil {
				return fmt.Errorf("failed to create Docker images config: %v", err)
			}
		}
	}

	return bm.registerWithMaster(config, true)
}

// BootstrapProjectFromConfig bootstraps a project using a configuration file
func (bm *BootstrapManager) BootstrapProjectFromConfig(projectName, configFile string, skipSystemd bool) error {
	// Validate project name
	if err := bm.paths.ValidateProjectName(projectName); err != nil {
		return fmt.Errorf("invalid project name: %v", err)
	}

	if bm.paths.ProjectExists(projectName) {
		return fmt.Errorf("project '%s' already exists", projectName)
	}

	// Load configuration from file
	config, err := bm.loadConfigFromFile(configFile)
	if err != nil {
		return fmt.Errorf("failed to load config file: %v", err)
	}

	// Override project name with the one provided as argument
	config.ProjectName = projectName

	// Set working directory if not specified
	if config.WorkingDir == "" {
		config.WorkingDir = bm.paths.GetProjectWorkingDir(projectName)
	}
	if config.LocalPath == "" {
		config.LocalPath = config.WorkingDir
	}
	if config.DeploymentType == "" {
		config.DeploymentType = "git"
	}

	if err := bm.paths.EnsureDirectories(); err != nil {
		return fmt.Errorf("failed to create directories: %v", err)
	}
	if err := bm.ensureGlobalCloudSettings(false, config); err != nil {
		fmt.Printf("Warning: global cloud settings: %v\n", err)
	}

	// Create directory structure
	if err := bm.paths.CreateProjectStructure(projectName); err != nil {
		return fmt.Errorf("failed to create project structure: %v", err)
	}

	// Create environment file
	if err := bm.createEnvironmentFile(config); err != nil {
		return fmt.Errorf("failed to create environment file: %v", err)
	}

	// Create Docker deployment configs if needed
	if config.DeploymentType == "docker" {
		if len(config.DockerImages) > 0 {
			if err := bm.createDockerImagesConfig(config); err != nil {
				return fmt.Errorf("failed to create Docker images config: %v", err)
			}
		}
	}

	return bm.registerWithMaster(config, false)
}

// addProjectToInventory adds or updates the project in projects.json
func (bm *BootstrapManager) addProjectToInventory(config *BootstrapConfig) error {
	invPath := bm.paths.GetProjectsFilePath()
	inv, err := projects.LoadInventory(invPath)
	if err != nil {
		return fmt.Errorf("load project inventory: %w", err)
	}
	location := filepath.Clean(os.ExpandEnv(config.LocalPath))
	if abs, err := filepath.Abs(location); err == nil {
		location = abs
	}
	configDir := bm.paths.GetProjectConfigDir(config.ProjectName)
	projects.AddProject(inv, config.ProjectName, location, configDir)
	if err := projects.SaveInventory(invPath, inv); err != nil {
		return fmt.Errorf("save project inventory: %w", err)
	}
	return nil
}

// loadConfigFromFile loads bootstrap configuration from a YAML file
func (bm *BootstrapManager) loadConfigFromFile(configFile string) (*BootstrapConfig, error) {
	data, err := os.ReadFile(configFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %v", err)
	}

	var config BootstrapConfig
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %v", err)
	}

	return &config, nil
}

// collectConfiguration collects configuration from user input
func (bm *BootstrapManager) collectConfiguration(projectName string) (*BootstrapConfig, error) {
	currentUser, err := user.Current()
	if err != nil {
		return nil, fmt.Errorf("failed to get current user: %v", err)
	}

	// Ask for deployment type first
	deploymentType := promptForInput("Enter deployment type (git or docker)", "git")
	if deploymentType != "git" && deploymentType != "docker" {
		deploymentType = "git" // Default to git if invalid
	}

	config := &BootstrapConfig{
		ProjectName:    projectName,
		DeploymentType: deploymentType,
		LocalPath:      promptForInput("Enter local deployment path", bm.paths.GetProjectWorkingDir(projectName)),
		DeployCommand:  promptForInput("Enter deploy command (optional)", ""),
		PollInterval:   promptForInput("Enter polling interval", "60s"),
		Port:           promptForInput("Enter HTTP server port", "8080"),
		SecureEnvPath:  promptForInput("Enter secure environment file path (optional)", ""),
		User:           currentUser.Username,
		WorkingDir:     bm.paths.GetProjectWorkingDir(projectName),
	}

	// Collect deployment-specific configuration
	switch deploymentType {
	case "git":
		config.RepoURL = promptForInput("Enter Git repository URL", "https://github.com/yourusername/yourrepo.git")
		config.SSHKeyPath = promptForInput("Enter SSH key path (optional)", "")
		config.GitToken = promptForInput("Enter Git token (optional)", "")
	case "docker":
		// For interactive mode, collect at least one image
		// Users can add more images by editing the config file later
		fmt.Println("\n📦 Docker Image Configuration")
		fmt.Println("You can add more images later by editing the configuration file.")

		imgCfg := DockerImageBootstrapConfig{}
		imgCfg.Image = promptForInput("Enter Docker image name (e.g., username/app or ghcr.io/username/app)", "")
		imgCfg.Registry = promptForInput("Enter Docker registry (e.g., docker.io, ghcr.io) [optional, auto-detected]", "")
		imgCfg.Username = promptForInput("Enter Docker registry username (optional)", "")
		imgCfg.Password = promptForInput("Enter Docker registry password (optional)", "")
		imgCfg.Token = promptForInput("Enter Docker registry token (optional)", "")

		// Support multiple compose files (comma-separated or space-separated)
		composeFilesInput := promptForInput("Enter docker-compose file(s) (optional, comma or space separated, relative to local_path)", "")
		if composeFilesInput != "" {
			// Split by comma or space
			composeFiles := strings.Fields(strings.ReplaceAll(composeFilesInput, ",", " "))
			imgCfg.DockerComposeFiles = composeFiles
		}

		imgCfg.DeployCommand = promptForInput("Enter deploy command for this image (e.g., 'docker compose up -d' or 'docker run ...')", "")

		config.DockerImages = []DockerImageBootstrapConfig{imgCfg}
	}

	return config, nil
}

// createEnvironmentFile creates the environment file for the project
func (bm *BootstrapManager) createEnvironmentFile(config *BootstrapConfig) error {
	// Default to "git" when DeploymentType is unset so env file contains BEACON_REPO_URL etc.
	if config.DeploymentType == "" {
		config.DeploymentType = "git"
	}

	envPath := bm.paths.GetProjectEnvFile(config.ProjectName)

	file, err := os.Create(envPath)
	if err != nil {
		return fmt.Errorf("failed to create environment file: %v", err)
	}
	defer util.Close(file, "environment file")

	tmpl, err := template.New("env").Parse(envTemplate)
	if err != nil {
		return fmt.Errorf("failed to parse template: %v", err)
	}

	if err := tmpl.Execute(file, config); err != nil {
		return fmt.Errorf("failed to execute template: %v", err)
	}

	fmt.Printf("✅ Created environment file: %s\n", envPath)
	if config.GitToken != "" {
		fmt.Printf("✅ Git token configured in environment file\n")
	} else {
		fmt.Printf("⚠️  Warning: No Git token configured (will use SSH key if provided)\n")
	}
	return nil
}

// createDockerImagesConfig creates a YAML file with Docker images configuration
func (bm *BootstrapManager) createDockerImagesConfig(config *BootstrapConfig) error {
	dockerImagesPath := filepath.Join(bm.paths.GetProjectConfigDir(config.ProjectName), "docker-images.yml")

	file, err := os.Create(dockerImagesPath)
	if err != nil {
		return fmt.Errorf("failed to create Docker images config file: %v", err)
	}
	defer util.Close(file, "Docker images config file")

	data, err := yaml.Marshal(config.DockerImages)
	if err != nil {
		return fmt.Errorf("failed to marshal Docker images config: %v", err)
	}

	if _, err := file.Write(data); err != nil {
		return fmt.Errorf("failed to write Docker images config: %v", err)
	}

	fmt.Printf("✅ Created Docker images configuration: %s\n", dockerImagesPath)
	return nil
}

// registerWithMaster commits execution intent last, after all project files exist.
func (bm *BootstrapManager) registerWithMaster(config *BootstrapConfig, interactive bool) error {
	deploy := true
	if config.StartDeployment != nil {
		deploy = *config.StartDeployment
	} else if interactive {
		deploy = promptYesNo("Start deployment now?")
	}
	var legacyUnits []string
	for _, system := range []bool{false, true} {
		if path := bm.paths.GetSystemdServiceFile(config.ProjectName, system); fileExists(path) {
			legacyUnits = append(legacyUnits, path)
		}
	}
	blockedByLegacy := deploy && len(legacyUnits) > 0
	if blockedByLegacy {
		deploy = false // never race a legacy supervisor while registering intent
	}
	if err := bm.addProjectToInventory(config); err != nil {
		return err
	}
	if err := identity.RegisterBootstrapProject(config.ProjectName, bm.paths.GetProjectMonitorFile(config.ProjectName), deploy); err != nil {
		return fmt.Errorf("register project with master: %w", err)
	}
	fmt.Printf("\n✅ Project %s registered with the master\n", config.ProjectName)
	fmt.Printf("📂 Config: %s\n", bm.paths.GetProjectConfigDir(config.ProjectName))
	fmt.Printf("📄 Environment: %s\n", bm.paths.GetProjectEnvFile(config.ProjectName))
	if blockedByLegacy {
		return fmt.Errorf("project registered without deployment: legacy units exist at %s; stop/disable them, then set this project's deployment_enabled to true in config.yaml", strings.Join(legacyUnits, ", "))
	}
	if deploy {
		if !bm.masterRunning() {
			if err := bm.startMaster(); err != nil {
				return fmt.Errorf("project registered; deployment pending because the master could not start: %w; run `beacon start`", err)
			}
		}
		fmt.Println("✅ Deployment requested — the master will start its watcher on project reload (within 2 seconds).")
		fmt.Println("   Deployment is asynchronous; use `beacon status` and the local Projects dashboard to check the result.")
	} else {
		fmt.Println("Deployment not started. Use `beacon projects redeploy " + config.ProjectName + "` when ready.")
		if !bm.masterRunning() {
			fmt.Println("Run `beacon start` to start the master and local dashboard.")
		}
	}
	fmt.Printf("Add project health checks at: %s (the master picks them up automatically).\n", bm.paths.GetProjectMonitorFile(config.ProjectName))
	fmt.Println("For boot persistence, install the master explicitly with `beacon service install`.")
	if len(legacyUnits) > 0 {
		fmt.Printf("Legacy deployment units remain at %s; stop/disable them before enabling master-owned deployment.\n", strings.Join(legacyUnits, ", "))
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (bm *BootstrapManager) ensureGlobalCloudSettings(interactive bool, bc *BootstrapConfig) error {
	gp, err := identity.UserConfigPath()
	if err != nil {
		return err
	}
	_, statErr := os.Stat(gp)
	if statErr == nil {
		return nil
	}
	if !os.IsNotExist(statErr) {
		return statErr
	}
	enabled := true
	if bc != nil && bc.CloudReportingEnabled != nil {
		enabled = *bc.CloudReportingEnabled
	} else if interactive && term.IsTerminal(int(os.Stdin.Fd())) {
		enabled = promptYesNo("Send this host's health status to Beacon cloud?")
	}
	if err := identity.MergeBootstrapCloudOnly(enabled); err != nil {
		return err
	}
	fmt.Printf("✅ Created global settings: %s (cloud_reporting=%v)\n", gp, enabled)
	return nil
}

func promptYesNo(prompt string) bool {
	for {
		fmt.Printf("%s [Y/n]: ", prompt)
		line := strings.ToLower(strings.TrimSpace(readInputLine()))
		switch line {
		case "":
			return true
		case "y", "yes":
			return true
		case "n", "no":
			return false
		default:
			fmt.Println("Please answer yes or no.")
		}
	}
}

// Read one line without consuming subsequent answers pasted into stdin.
func readInputLine() string {
	var line strings.Builder
	var b [1]byte
	for {
		n, err := os.Stdin.Read(b[:])
		if n > 0 {
			if b[0] == '\n' {
				break
			}
			line.WriteByte(b[0])
		}
		if err != nil {
			break
		}
	}
	return line.String()
}

func resolveBeaconExecutable() string {
	if p, err := os.Executable(); err == nil && p != "" {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	return "/usr/local/bin/beacon"
}

// promptForInput roadmap the user for input with a default value
func promptForInput(prompt, defaultValue string) string {
	if defaultValue != "" {
		fmt.Printf("%s [%s]: ", prompt, defaultValue)
	} else {
		fmt.Printf("%s: ", prompt)
	}

	input := strings.TrimSpace(readInputLine())

	if input == "" {
		return defaultValue
	}
	return input
}

// Environment file template
const envTemplate = `# Beacon project environment file for {{.ProjectName}}

# Deployment type: "git" or "docker"
BEACON_DEPLOYMENT_TYPE={{.DeploymentType}}

{{- if eq .DeploymentType "git"}}
# Git repository configuration
# Repository URL (supports both HTTPS and SSH)
BEACON_REPO_URL={{.RepoURL}}

# Path to SSH private key (optional, for SSH URLs)
{{- if .SSHKeyPath}}
BEACON_SSH_KEY_PATH={{.SSHKeyPath}}
{{- end}}

# Personal access token (optional, for HTTPS URLs)
{{- if .GitToken}}
BEACON_GIT_TOKEN={{.GitToken}}
{{- end}}
{{- else if eq .DeploymentType "docker"}}
# Docker registry configuration
# Docker images are configured in docker-images.yml file in the project config directory
# See: ~/.beacon/config/projects/{{.ProjectName}}/docker-images.yml
{{- end}}

# Local deployment path
BEACON_LOCAL_PATH={{.LocalPath}}

# Deploy command (optional)
{{- if .DeployCommand}}
BEACON_DEPLOY_CMD={{.DeployCommand}}
{{- end}}

# Polling interval
BEACON_POLL_INTERVAL={{.PollInterval}}

# HTTP server port
BEACON_PORT={{.Port}}

# Secure environment file path (optional)
{{- if .SecureEnvPath}}
BEACON_SECURE_ENV_PATH={{.SecureEnvPath}}
{{- end}}

# Project metadata
BEACON_PROJECT_NAME={{.ProjectName}}
{{if .ProjectEnv}}
BEACON_PROJECT_ENV={{.ProjectEnv}}
{{end}}
BEACON_USER={{.User}}
BEACON_WORKING_DIR={{.WorkingDir}}
`

// BootstrapCommand creates the bootstrap command
func BootstrapCommand() *cobra.Command {
	var skipSystemd bool
	var useSystemService bool
	var configFile string

	cmd := &cobra.Command{
		Use:   "bootstrap [project-name]",
		Short: "Bootstrap a new Beacon project",
		Long: `Bootstrap a new Beacon project with unified configuration management.

This command will:
- Create project directories in ~/.beacon/config/projects/
- Set up environment configuration
- Register the project with the master (no per-project systemd services)
- Ask whether to deploy immediately (default Yes); the master supervises deployment
- Handle all path management automatically

You can specify a configuration file using -f flag for non-interactive setup:
  beacon bootstrap myapp                    # Interactive setup
  beacon bootstrap myapp -f config.yml     # Use config file
  # File-based setup defaults to immediate deployment; set start_deployment: false to opt out.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			bm, err := NewBootstrapManager(useSystemService)
			if err != nil {
				return err
			}
			if configFile != "" {
				return bm.BootstrapProjectFromConfig(args[0], configFile, skipSystemd)
			}
			return bm.BootstrapProject(args[0], skipSystemd)
		},
	}

	cmd.Flags().BoolVar(&skipSystemd, "skip-systemd", false, "Deprecated: bootstrap never creates systemd services")
	cmd.Flags().BoolVar(&useSystemService, "system-service", false, "Deprecated: install the master explicitly with beacon service install")
	cmd.Flags().Lookup("skip-systemd").Deprecated = "bootstrap never creates systemd services"
	cmd.Flags().Lookup("system-service").Deprecated = "use beacon service install for the master"
	cmd.Flags().StringVarP(&configFile, "config", "f", "", "Path to bootstrap configuration file")

	return cmd
}
