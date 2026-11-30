//go:build windows

package workbench

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/lima-vm/lima/v2/pkg/guestidentity"
	"github.com/lima-vm/lima/v2/pkg/limayaml"
)

func TestQuickDeviceResetUsesWindowsStorageContext(t *testing.T) {
	for _, storage := range []string{"direct", "CageData", "migrated"} {
		t.Run(storage, func(t *testing.T) {
			storageOutsideAppData(t)
			s := testServer(t)
			profile, err := guestprofile.Create(s.profile, guestprofile.Options{Hostname: "ORIGINAL"})
			if err != nil {
				t.Fatal(err)
			}
			if storage != "direct" {
				previous, err := cage.GetStorageLocation(s.profile)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := cage.MoveStorage(context.Background(), s.profile, filepath.Join(t.TempDir(), storage), previous, nil); err != nil {
					t.Fatal(err)
				}
			}
			name := cage.InstanceName(s.profile, s.environmentDir())
			dir := filepath.Join(s.profile, "state", "lima", name)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			identity, err := guestidentity.New()
			if err != nil {
				t.Fatal(err)
			}
			identity.Hostname = profile.Hostname
			encoded, err := json.Marshal(identity)
			if err != nil {
				t.Fatal(err)
			}
			config := filepath.Join(dir, "lima.yaml")
			yaml := fmt.Sprintf("vmType: qemu\nimages:\n- location: https://example.invalid/debian.qcow2\n  arch: x86_64\nmounts: []\nguestIdentity: %s\n", encoded)
			if err := os.WriteFile(config, []byte(yaml), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("LIMA_HOME", "unrelated-lima-home")
			t.Setenv("CAGE_LOGICAL_LIMA_HOME", "unrelated-logical-home")
			cleanupFailed := false
			s.deviceReset = deviceResetHooks{
				stopEnv:  func() error { return nil },
				startEnv: func(bool) error { return nil },
				runGuestReset: func(_ context.Context, req map[string]any) ([]byte, error) {
					if req["action"] == "inspect" {
						return []byte(`{"version":1}`), nil
					}
					if cleanupFailed {
						return []byte(`{"status":"partial","os_rotated":true,"outcomes":[{"id":"browser_profile","status":"error"}]}`), nil
					}
					return json.Marshal(map[string]any{"status": "ok", "os_rotated": true})
				},
			}
			for round := range 2 {
				if err := s.executeQuickDeviceReset(nil, false); err != nil {
					t.Fatalf("quick reset %d through %s storage: %v", round+1, storage, err)
				}
				last := s.loadLastDeviceResetResult()
				if last == nil || last.Incomplete || last.CompletedAt == 0 || last.Stage != "" {
					t.Fatalf("successful reset was not recorded as complete: %+v", last)
				}
				data, err := os.ReadFile(config)
				if err != nil {
					t.Fatal(err)
				}
				cfg, err := limayaml.Load(context.Background(), data, config)
				if err != nil {
					t.Fatal(err)
				}
				if cfg.GuestIdentity == nil || cfg.GuestIdentity.UUID == identity.UUID || cfg.GuestIdentity.MACAddress == identity.MACAddress {
					t.Fatalf("reset did not persist fresh hardware: %+v", cfg.GuestIdentity)
				}
				current, err := guestprofile.Load(s.profile)
				if err != nil || current.Hostname != cfg.GuestIdentity.Hostname {
					t.Fatalf("profile and hardware disagree: %+v, %v", current, err)
				}
				identity = cfg.GuestIdentity
				if got := os.Getenv("LIMA_HOME"); got != "unrelated-lima-home" {
					t.Fatalf("reset leaked LIMA_HOME: %q", got)
				}
				if got := os.Getenv("CAGE_LOGICAL_LIMA_HOME"); got != "unrelated-logical-home" {
					t.Fatalf("reset leaked logical home: %q", got)
				}
			}
			cleanupFailed = true
			if err := s.executeQuickDeviceReset([]string{"browser_profile"}, false); err == nil {
				t.Fatal("partial cleanup returned success")
			}
			last := s.loadLastDeviceResetResult()
			if last == nil || !last.Incomplete || last.CompletedAt != 0 || len(last.SkippedItems) != 1 || last.SkippedItems[0] != "browser_profile" {
				t.Fatalf("partial cleanup was not persisted through %s storage: %+v", storage, last)
			}
			if err := host.CheckPrivateFile(s.deviceResetLastResultPath()); err != nil {
				t.Fatalf("reset result lost its private permissions: %v", err)
			}
		})
	}
}
