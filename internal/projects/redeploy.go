package projects

import (
	"context"
	"fmt"
	"os"

	"beacon/internal/config"
	"beacon/internal/deploy"
	"beacon/internal/state"
	"beacon/internal/util"

	"github.com/spf13/cobra"
)

func createRedeployCommand(pm *ProjectManager) *cobra.Command {
	var tag string
	var follow bool
	cmd := &cobra.Command{Use: "redeploy <project-name>", Short: "Redeploy a project or pin a Git tag", Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error { return pm.RedeployVersion(args[0], tag, follow) }}
	cmd.Flags().StringVar(&tag, "tag", "", "Deploy and pin a GitHub tag, including an older release")
	cmd.Flags().BoolVar(&follow, "follow-latest", false, "Deploy latest and resume automatic updates")
	cmd.MarkFlagsMutuallyExclusive("tag", "follow-latest")
	return cmd
}

// Redeploy runs a full deploy cycle for a project.
func (pm *ProjectManager) Redeploy(projectName string) error {
	return pm.RedeployVersion(projectName, "", false)
}
func (pm *ProjectManager) RedeployVersion(projectName, requestedTag string, follow bool) error {
	if err := pm.paths.ValidateProjectName(projectName); err != nil {
		return err
	}
	if !pm.paths.ProjectExists(projectName) {
		return fmt.Errorf("project %q not found (run `beacon projects list` to see available projects)", projectName)
	}

	envFile := pm.paths.GetProjectEnvFile(projectName)
	if _, err := os.Stat(envFile); err != nil {
		return fmt.Errorf("env file not found: %s", envFile)
	}

	if err := util.LoadEnvFile(envFile); err != nil {
		return fmt.Errorf("load env file: %w", err)
	}

	cfg := config.Load()

	cfg.ProjectName = projectName
	status := state.NewProjectStatus(pm.paths.BaseDir, projectName)
	if requestedTag != "" || follow {
		if cfg.DeploymentType != "" && cfg.DeploymentType != "git" {
			return fmt.Errorf("tag controls require a Git project")
		}
	}
	if requestedTag != "" {
		if err := deploy.VerifyGitHubTag(context.Background(), cfg, requestedTag); err != nil {
			return err
		}
		return deploy.DeployPinned(cfg, requestedTag, status)
	}
	if follow {
		return deploy.FollowLatest(cfg, status)
	}

	fmt.Printf("Deploying %s (%s) from %s\n", projectName, cfg.DeploymentType, cfg.LocalPath)

	tag := status.Pinned()
	if cfg.DeploymentType == "" || cfg.DeploymentType == "git" {
		if tag == "" {
			tag = deploy.LatestGitTag(cfg)
		}
		if tag != "" {
			fmt.Printf("Deploying latest tag: %s\n", tag)
		} else {
			fmt.Println("No Git tags found; deploying default branch.")
		}
	}

	if err := deploy.Deploy(cfg, tag, status); err != nil {
		return err
	}

	fmt.Printf("Redeploy of %s complete.\n", projectName)
	return nil
}
