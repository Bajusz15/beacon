package identity

import (
	"fmt"
	"sync"
	"testing"
)

func TestProjectRegistrationSurvivesConcurrentHeartbeatCaching(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	cfg := &UserConfig{APIKey: "test-key", DeviceName: "host"}
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 40)
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			errs <- RegisterBootstrapProject(fmt.Sprintf("app%d", i), "/monitor.yml", true)
		}(i)
		go func() { defer wg.Done(); errs <- CacheDeviceID(cfg, "device") }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := LoadUserConfig()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projects) != 20 || got.DeviceID != "device" {
		t.Fatalf("lost config updates: %+v", got)
	}
	if err := RemoveMasterProject("app0"); err != nil {
		t.Fatal(err)
	}
	if err := CacheDeviceID(cfg, "device"); err != nil {
		t.Fatal(err)
	}
	got, err = LoadUserConfig()
	if err != nil || len(got.Projects) != 19 {
		t.Fatalf("removed project restored: %+v, %v", got, err)
	}
}

func TestStaleHeartbeatCannotRestoreOldGatewayIdentity(t *testing.T) {
	t.Setenv("BEACON_HOME", t.TempDir())
	old := &UserConfig{APIKey: "old-key", DeviceName: "host", CloudURL: "https://old.example/api"}
	current := &UserConfig{APIKey: "new-key", DeviceName: "host", CloudURL: "https://new.example/api"}
	if err := current.Save(); err != nil {
		t.Fatal(err)
	}
	if err := CacheDeviceID(old, "old-device"); err != nil {
		t.Fatal(err)
	}
	got, err := LoadUserConfig()
	if err != nil || got.DeviceID != "" || got.CloudURL != current.CloudURL {
		t.Fatalf("stale response changed identity: %+v, %v", got, err)
	}
}
