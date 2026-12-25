package bootstrap

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"beacon/internal/identity"
)

func TestMain(m *testing.M) {
	home, err := os.MkdirTemp("", "beacon-bootstrap-tests-")
	if err != nil {
		panic(err)
	}
	if err := os.Setenv("HOME", home); err != nil {
		panic(err)
	}
	if err := os.Unsetenv("BEACON_HOME"); err != nil {
		panic(err)
	}
	code := m.Run()
	if err := os.RemoveAll(home); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

func TestBootstrapRegistersDeploymentConsentWithoutSystemd(t *testing.T) {
	for _, choice := range []string{"", "start_deployment: true\n", "start_deployment: false\n"} {
		t.Run(strings.TrimSpace(choice), func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("BEACON_HOME", filepath.Join(home, ".beacon"))
			bm, err := NewBootstrapManager(true) // legacy scope cannot install a unit
			if err != nil {
				t.Fatal(err)
			}
			starts := 0
			bm.masterRunning = func() bool { return false }
			bm.startMaster = func() error { starts++; return nil }
			path := filepath.Join(home, "bootstrap.yml")
			body := choice + "deployment_type: git\nrepo_url: /local/repository\ncloud_reporting_enabled: false\n"
			if err := os.WriteFile(path, []byte(body), 0600); err != nil {
				t.Fatal(err)
			}
			if err := bm.BootstrapProjectFromConfig("demo", path, false); err != nil {
				t.Fatal(err)
			}
			uc, err := identity.LoadUserConfig()
			if err != nil {
				t.Fatal(err)
			}
			want := !strings.Contains(choice, "false")
			if len(uc.Projects) != 1 || uc.Projects[0].DeploymentEnabled != want {
				t.Fatalf("wrong durable registration: %+v", uc.Projects)
			}
			if (starts == 1) != want {
				t.Fatalf("starts=%d; deployment=%v", starts, want)
			}
			for _, unit := range []string{"beacon@demo.service", "beacon-master.service"} {
				if _, err := os.Stat(filepath.Join(home, ".config/systemd/user", unit)); !os.IsNotExist(err) {
					t.Fatalf("bootstrap created systemd unit %s", unit)
				}
			}
			before, err := os.ReadFile(bm.paths.GetProjectEnvFile("demo"))
			if err != nil {
				t.Fatal(err)
			}
			if err := bm.BootstrapProjectFromConfig("demo", path, false); err == nil {
				t.Fatal("existing project was overwritten")
			}
			after, err := os.ReadFile(bm.paths.GetProjectEnvFile("demo"))
			if err != nil || string(before) != string(after) {
				t.Fatal("rerun changed existing environment")
			}
		})
	}
}

func TestBootstrapMasterFailurePreservesRegistration(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BEACON_HOME", filepath.Join(home, ".beacon"))
	bm, err := NewBootstrapManager(false)
	if err != nil {
		t.Fatal(err)
	}
	bm.masterRunning = func() bool { return false }
	bm.startMaster = func() error { return errors.New("test startup failed") }
	path := filepath.Join(home, "bootstrap.yml")
	if err := os.WriteFile(path, []byte("cloud_reporting_enabled: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err = bm.BootstrapProjectFromConfig("pending", path, true)
	if err == nil || !strings.Contains(err.Error(), "deployment pending") {
		t.Fatalf("error=%v", err)
	}
	uc, err := identity.LoadUserConfig()
	if err != nil || uc == nil || len(uc.Projects) != 1 || !uc.Projects[0].DeploymentEnabled {
		t.Fatalf("registration lost: %+v, %v", uc, err)
	}
}

func TestPromptDeploymentDefaultAndExplicitNo(t *testing.T) {
	original := os.Stdin
	t.Cleanup(func() { os.Stdin = original })
	path := filepath.Join(t.TempDir(), "answers")
	if err := os.WriteFile(path, []byte("\nn\n"), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	os.Stdin = f
	if !promptYesNo("Start deployment now?") {
		t.Fatal("empty answer must mean Yes")
	}
	if promptYesNo("Start deployment now?") {
		t.Fatal("explicit No must disable deployment")
	}
}

func TestLegacyUnitBlocksCompetingDeploymentWatcher(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("BEACON_HOME", filepath.Join(home, ".beacon"))
	bm, err := NewBootstrapManager(false)
	if err != nil {
		t.Fatal(err)
	}
	unit := bm.paths.GetSystemdServiceFile("legacy", false)
	if err := os.MkdirAll(filepath.Dir(unit), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unit, []byte("existing operator-managed unit"), 0644); err != nil {
		t.Fatal(err)
	}
	bm.masterRunning = func() bool { return false }
	bm.startMaster = func() error { t.Fatal("legacy unit must block startup"); return nil }
	path := filepath.Join(home, "bootstrap.yml")
	if err := os.WriteFile(path, []byte("cloud_reporting_enabled: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err = bm.BootstrapProjectFromConfig("legacy", path, false)
	if err == nil || !strings.Contains(err.Error(), "legacy units exist") {
		t.Fatalf("error=%v", err)
	}
	uc, err := identity.LoadUserConfig()
	if err != nil || len(uc.Projects) != 1 || uc.Projects[0].DeploymentEnabled {
		t.Fatalf("unsafe deployment consent: %+v, %v", uc, err)
	}
	contents, err := os.ReadFile(unit)
	if err != nil || string(contents) != "existing operator-managed unit" {
		t.Fatal("legacy unit was changed")
	}
}
