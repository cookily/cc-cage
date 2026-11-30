package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/guestprofile"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/Lee-xeo/Claude-Cage/internal/vm"
	"github.com/lima-vm/lima/v2/pkg/guestidentity"
)

func TestQuickDeviceResetChecksInstanceBeforeGuestChanges(t *testing.T) {
	s := testServer(t)
	if _, err := guestprofile.Create(s.profile, guestprofile.Options{}); err != nil {
		t.Fatal(err)
	}
	guestState := filepath.Join(t.TempDir(), "guest-state")
	if err := os.WriteFile(guestState, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	readErr := &os.PathError{Op: "open", Path: "missing/lima.yaml", Err: os.ErrNotExist}
	s.deviceReset = deviceResetHooks{
		currentLima: func(context.Context, string) (vm.IdentityInfo, error) {
			return vm.IdentityInfo{}, readErr
		},
		runGuestReset: func(_ context.Context, req map[string]any) ([]byte, error) {
			if req["action"] == "reset" {
				if err := os.WriteFile(guestState, []byte("rotated"), 0600); err != nil {
					return nil, err
				}
			}
			return []byte(`{"version":1,"status":"ok"}`), nil
		},
		stopEnv: func() error { return nil },
		rotateLima: func(context.Context, string, *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
			return nil, false, readErr
		},
	}
	err := s.executeQuickDeviceReset([]string{"browser_profile"}, true)
	if !errors.Is(err, readErr) {
		t.Fatalf("lost instance lookup error: %v", err)
	}
	if got, err := os.ReadFile(guestState); err != nil || string(got) != "original" {
		t.Fatalf("guest changed before instance lookup succeeded: %q, %v", got, err)
	}
}

// A container's old identity serves the summary only: not reading it (a
// broken container.json, an engine that does not answer) does not stop the
// quick switch, which a virtual machine's does.
func TestQuickDeviceResetContainerGoesOnWithoutOldIdentity(t *testing.T) {
	s := testServer(t)
	if _, err := guestprofile.Create(s.profile, guestprofile.Options{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.profile, "container.json"), []byte("not json"), 0600); err != nil {
		t.Fatal(err)
	}
	var resets int
	s.deviceReset = deviceResetHooks{
		currentLima: func(context.Context, string) (vm.IdentityInfo, error) {
			t.Error("a container was looked up as a virtual machine")
			return vm.IdentityInfo{}, errors.New("not a VM")
		},
		runGuestReset: func(_ context.Context, req map[string]any) ([]byte, error) {
			if req["action"] == "reset" {
				resets++
				if req["rotate_ssh"] != false || req["old_mac"] != nil {
					t.Errorf("container reset asked for VM changes: %v", req)
				}
			}
			return []byte(`{"version":1,"status":"ok"}`), nil
		},
		stopEnv:  func() error { return nil },
		startEnv: func(bool) error { return nil },
		rotateLima: func(context.Context, string, *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
			t.Error("a container's Lima identity was rotated")
			return nil, false, nil
		},
	}
	if err := s.executeQuickDeviceReset([]string{"browser_profile"}, true); err != nil {
		t.Fatal(err)
	}
	if resets != 1 {
		t.Fatal("the guest was not reset:", resets)
	}
	if last := s.loadLastDeviceResetResult(); last == nil || last.Incomplete {
		t.Fatalf("result: %+v", last)
	}
}

func TestQuickDeviceResetReportsCleanupFailure(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		startErr     error
	}{
		{name: "partial", status: "partial"},
		{name: "inconsistent status", status: "ok"},
		{name: "restart failed", status: "partial", startErr: errors.New("restart failed")},
		{name: "network failed", status: "partial", startErr: networkCheckError{errors.New("network failed")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testServer(t)
			profile, err := guestprofile.Create(s.profile, guestprofile.Options{Hostname: "ORIGINAL"})
			if err != nil {
				t.Fatal(err)
			}
			id, err := guestidentity.New()
			if err != nil {
				t.Fatal(err)
			}
			id.Hostname = profile.Hostname
			var hardware *guestidentity.Identity
			s.deviceReset = deviceResetHooks{
				currentLima: func(context.Context, string) (vm.IdentityInfo, error) {
					return vm.IdentityInfo{VMType: "qemu", Identity: id}, nil
				},
				runGuestReset: func(_ context.Context, req map[string]any) ([]byte, error) {
					if req["action"] == "inspect" {
						return []byte(`{"version":1}`), nil
					}
					return json.Marshal(map[string]any{
						"status": tc.status, "os_rotated": true,
						"outcomes": []map[string]string{
							{"id": "browser_profile", "status": "error", "reason": "permission denied"},
							{"id": "claude_code", "status": "cleaned"},
						},
					})
				},
				stopEnv: func() error { return nil },
				rotateLima: func(_ context.Context, _ string, next *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
					hardware = next
					return id, false, nil
				},
				startEnv: func(bool) error {
					current, err := guestprofile.Load(s.profile)
					if err != nil || hardware == nil || current.Hostname != hardware.Hostname || current.Hostname == "ORIGINAL" {
						t.Fatalf("restart received inconsistent identity: profile=%+v hardware=%+v err=%v", current, hardware, err)
					}
					return tc.startErr
				},
			}
			err = s.executeQuickDeviceReset([]string{"browser_profile", "claude_code"}, false)
			stage := "清理所选资料"
			var netErr networkCheckError
			if tc.startErr != nil && !errors.As(tc.startErr, &netErr) {
				stage = "重新启动环境"
			} else {
				failure, ok := usererror.AsFailure(err)
				if !ok || failure.Level != usererror.LevelWarn {
					t.Fatalf("failed cleanup must report an incomplete reset with a usable environment: %v", err)
				}
				if _, submitErr := s.jobs.submit(&sync.Mutex{}, "device-reset", 0, nil, nil, func() error { return err }); submitErr != nil {
					t.Fatal(submitErr)
				}
				job := waitDeviceResetJob(t, s)
				if job.Failure == nil || job.Failure.Level != usererror.LevelWarn || len(job.Failure.Tools) == 0 {
					t.Fatalf("job lost the actionable cleanup warning: %+v", job.Failure)
				}
				if tc.startErr != nil && !strings.Contains(job.Error, "联网检查未通过") {
					t.Fatalf("job hid the network check failure: %s", job.Error)
				}
			}
			if tc.startErr != nil && !errors.Is(err, tc.startErr) {
				t.Fatalf("lost startup failure: %v", err)
			}
			last := s.loadLastDeviceResetResult()
			if last == nil || !last.Incomplete || last.CompletedAt != 0 || last.Stage != stage || last.After.Hostname != hardware.Hostname {
				t.Fatalf("lost incomplete cleanup result: %+v", last)
			}
			if len(last.SkippedItems) != 1 || last.SkippedItems[0] != "browser_profile" || len(last.CleanedItems) != 1 || last.CleanedItems[0] != "claude_code" {
				t.Fatalf("lost cleanup outcomes: %+v", last)
			}
		})
	}
}

func TestQuickDeviceResetKeepsIncompleteResult(t *testing.T) {
	s := testServer(t)
	profile, err := guestprofile.Create(s.profile, guestprofile.Options{Hostname: "ORIGINAL"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := guestidentity.New()
	if err != nil {
		t.Fatal(err)
	}
	id.Hostname = profile.Hostname
	writeErr := errors.New("hardware identity write failed")
	batch := strings.Repeat("b", 32)
	s.deviceReset = deviceResetHooks{
		currentLima: func(context.Context, string) (vm.IdentityInfo, error) {
			return vm.IdentityInfo{VMType: "qemu", Identity: id}, nil
		},
		runGuestReset: func(_ context.Context, req map[string]any) ([]byte, error) {
			if req["action"] == "inspect" {
				return []byte(`{"version":1}`), nil
			}
			return json.Marshal(map[string]any{
				"status": "ok", "batch_id": batch, "os_rotated": true,
				"outcomes": []map[string]string{{"id": "browser_profile", "status": "cleaned"}},
			})
		},
		stopEnv: func() error { return nil },
		rotateLima: func(context.Context, string, *guestidentity.Identity) (*guestidentity.Identity, bool, error) {
			return nil, false, writeErr
		},
	}
	if err := s.executeQuickDeviceReset([]string{"browser_profile"}, false); !errors.Is(err, writeErr) {
		t.Fatalf("lost hardware write error: %v", err)
	}
	last := s.loadLastDeviceResetResult()
	if last == nil || last.CompletedAt != 0 || last.BatchID != batch || !last.OSRotated {
		t.Fatalf("lost partial reset state: %+v", last)
	}
	data, err := os.ReadFile(s.deviceResetLastResultPath())
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["incomplete"] != true || saved["stage"] != "写入硬件身份" {
		t.Fatalf("incomplete reset has no failure stage: %+v", saved)
	}
	if len(last.CleanedItems) != 1 || last.CleanedItems[0] != "browser_profile" {
		t.Fatalf("lost cleaned items: %+v", last.CleanedItems)
	}
	unchanged, err := guestprofile.Load(s.profile)
	if err != nil || unchanged.Hostname != "ORIGINAL" {
		t.Fatalf("profile committed before hardware: %+v, %v", unchanged, err)
	}
}
