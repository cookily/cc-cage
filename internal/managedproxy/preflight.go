package managedproxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
)

var (
	preflightPhysicalInterface = PhysicalInterface
	preflightCorePath          = CorePath
)

// PreflightProxy is a short-lived, isolated core instance used to probe
// candidate bootstrap/guest DNS settings without altering the active proxy.
type PreflightProxy struct {
	Endpoint string
	cleanup  func()
}

// Close stops the temporary core process and removes its temporary files.
func (p *PreflightProxy) Close() {
	if p != nil && p.cleanup != nil {
		p.cleanup()
	}
}

func preflightSocketPath(profile string) (sockPath, cleanupDir string, err error) {
	if runtime.GOOS == "windows" {
		// Use the same private ASCII directory and 11-byte filename budget as
		// WindowsSocket so AF_UNIX works outside AppData/Temp (#484) without
		// colliding with the active core's proxy.sock.
		dir, err := host.PrivateSocketDir(filepath.Clean(profile), len(`\proxy.sock`), true)
		if err != nil {
			return "", "", err
		}
		return filepath.Join(dir, "p"+Token()[:4]+".sock"), "", nil
	}
	dir, err := os.MkdirTemp("/tmp", fmt.Sprintf("cage-pf-%d-", os.Getuid()))
	if err != nil {
		return "", "", err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		_ = os.RemoveAll(dir)
		return "", "", err
	}
	return filepath.Join(dir, "control.sock"), dir, nil
}

// Mihomo's mixed listener binds both TCP and UDP to the same loopback port.
// Hold both reservations until the caller is about to start the core.
func reserveMixedPort() (int, func(), error) {
	var lastErr error
	for range 16 {
		tcp, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return 0, nil, err
		}
		udp, err := net.ListenPacket("udp4", tcp.Addr().String())
		if err == nil {
			return tcp.Addr().(*net.TCPAddr).Port, func() {
				_ = tcp.Close()
				_ = udp.Close()
			}, nil
		}
		_ = tcp.Close()
		lastErr = err
	}
	return 0, nil, lastErr
}

// StartPreflight starts an isolated Mihomo instance for s's route with
// candidate DNS resolvers, a fresh loopback port, and one-time credentials.
// The active profile's proxy configuration, control socket, and running core
// are never modified.
func StartPreflight(ctx context.Context, profile string, s Store) (*PreflightProxy, error) {
	if _, err := s.Route(); err != nil {
		return nil, err
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "windows" && runtime.GOOS != "linux" {
		return nil, errors.New("内置代理不支持当前系统")
	}
	iface, err := preflightPhysicalInterface(ctx)
	if err != nil {
		return nil, err
	}
	core, err := preflightCorePath()
	if err != nil {
		return nil, err
	}
	port, releasePort, err := reserveMixedPort()
	if err != nil {
		return nil, fmt.Errorf("无法为候选代理探测分配本机端口：%w", err)
	}
	defer releasePort()

	// The config holds node credentials: keep it in the private profile, where
	// SweepPreflight finds it if this process dies before cleanup.
	if err := host.EnsurePrivateDir(Dir(profile)); err != nil {
		return nil, err
	}
	workDir, err := os.MkdirTemp(Dir(profile), preflightDirPrefix+"*")
	if err != nil {
		return nil, err
	}
	// Protect the directory before the lock marks it as ours: on Windows this
	// also hands an elevated launch's directory from Administrators to the user.
	if err := host.EnsurePrivateDir(workDir); err != nil {
		_ = os.RemoveAll(workDir)
		return nil, err
	}
	owner, err := lockPreflightDir(workDir)
	if err != nil {
		_ = os.RemoveAll(workDir)
		return nil, err
	}
	cleanupWork := func() {
		_ = owner.Close()
		_ = os.RemoveAll(workDir)
	}

	sockPath, sockCleanupDir, err := preflightSocketPath(profile)
	if err != nil {
		cleanupWork()
		return nil, err
	}
	cleanupFiles := func() {
		_ = os.Remove(sockPath)
		if sockCleanupDir != "" {
			_ = os.RemoveAll(sockCleanupDir)
		}
		cleanupWork()
	}

	candidate := s
	candidate.Port = port
	candidate.Auth = Token()
	raw, err := candidate.runtimeWithSocket(sockPath)
	if err != nil {
		cleanupFiles()
		return nil, err
	}
	raw, err = BindInterface(raw, iface)
	if err != nil {
		cleanupFiles()
		return nil, err
	}
	configPath := filepath.Join(workDir, "config.yaml")
	if err := Write(configPath, raw); err != nil {
		cleanupFiles()
		return nil, err
	}

	valCtx, valCancel := context.WithTimeout(ctx, 15*time.Second)
	valCmd := exec.CommandContext(valCtx, core, "-t", "-d", workDir, "-f", configPath)
	host.HideCommandWindow(valCmd)
	valCmd.Env = coreEnvironment(workDir)
	valOut := diagnostics.New(profile).Stream("proxy-validation", "error")
	valCmd.Stdout, valCmd.Stderr = valOut, valOut
	valErr := valCmd.Run()
	valCancel()
	_ = valOut.Close()
	if valErr != nil {
		cleanupFiles()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("随附的 Mihomo 核心未通过配置校验，请核对节点协议和参数；可在“设置 → 环境与恢复 → 诊断包”中导出诊断包查看校验记录；原配置已保留")
	}

	_ = os.Remove(sockPath)
	logStream := diagnostics.New(profile).Stream("proxy-preflight", "warn")
	cmd := exec.Command(core, "-d", workDir, "-f", configPath)
	host.HideCommandWindow(cmd)
	cmd.Env = coreEnvironment(workDir)
	cmd.Stdout, cmd.Stderr = logStream, logStream
	releasePort()
	if err := cmd.Start(); err != nil {
		_ = logStream.Close()
		cleanupFiles()
		return nil, err
	}
	if err := recordPreflightCore(workDir, cmd.Process.Pid); err != nil {
		diagnostics.Log("warn", "proxy", "preflight core record failed: "+err.Error())
	}

	done := make(chan struct{})
	var exitErr error
	go func() {
		exitErr = cmd.Wait()
		_ = logStream.Close()
		close(done)
	}()

	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
			cleanupFiles()
		})
	}

	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(coreReadyTimeout)
	defer deadline.Stop()
	var lastErr error
	for {
		select {
		case <-done:
			cleanup()
			return nil, errors.Join(ErrCoreExited, &coreError{stage: "preflight.exit", err: exitErr})
		case <-ctx.Done():
			cleanup()
			return nil, ctx.Err()
		case <-deadline.C:
			cleanup()
			return nil, errors.Join(ErrCoreNotReady, lastErr)
		case <-ticker.C:
			lastErr = checkRunningSocket(ctx, sockPath, iface, candidate)
			if lastErr == nil {
				// /configs can still report a port after a UDP bind failure
				// has caused Mihomo to close the matching TCP listener.
				conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp4", fmt.Sprintf("127.0.0.1:%d", port))
				if err != nil {
					lastErr = &coreError{stage: "preflight.listener", err: err}
					continue
				}
				_ = conn.Close()
				if err := host.ProtectFile(sockPath); err != nil {
					cleanup()
					return nil, &coreError{stage: "preflight.socket.protect", err: err}
				}
				return &PreflightProxy{Endpoint: candidate.Endpoint(), cleanup: cleanup}, nil
			}
		}
	}
}
