// Package appupdate checks and downloads releases through the 前置 of the
// environment's route first, then host networking, then the whole route
// (updateClient says when the next one is used).
// Signature verification and application replacement belong to the native app.
package appupdate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
	"github.com/Lee-xeo/Claude-Cage/internal/usererror"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
	"golang.org/x/mod/semver"
)

const repository = catalog.Repository
const releasesURL = catalog.ReleasesURL
const maxArchive = catalog.MaxArchive
const metadataTimeout = 2 * time.Minute

var (
	downloadAttempts = 6
	downloadStall    = 60 * time.Second
	downloadBackoff  = 3 * time.Second
)

const maxMetadata = 4 << 20

type asset = catalog.Asset
type release = catalog.Release
type candidate = catalog.Candidate

// State is one line of the native launcher's private update process protocol.
// ArchivePath is returned only to the native launcher, never as a download URL.
type State struct {
	Phase          string `json:"phase"`
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion,omitempty"`
	ReceivedBytes  int64  `json:"receivedBytes,omitempty"`
	TotalBytes     int64  `json:"totalBytes,omitempty"`
	Message        string `json:"message,omitempty"`
	Retryable      bool   `json:"retryable,omitempty"`
	RetryAt        string `json:"retryAt"`
	ArchivePath    string `json:"archivePath,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	// StagePath is the folder patched from the installed one, beside
	// ArchivePath, which is then the release's update installer (Windows).
	StagePath string     `json:"stagePath,omitempty"`
	selected  *candidate // original catalog entry, never accepted from JSON or flags
}

// Check uses the same release channel and transport as the native updaters.
// Checking a fresh installation does not require creating a profile.
func Check(ctx context.Context, configPath string) (State, error) {
	client := updateClient(configPath)
	defer client.CloseIdleConnections()
	state, selected, err := checkRelease(ctx, client)
	state.selected = selected
	return state, err
}

func checkRelease(ctx context.Context, client *http.Client) (State, *candidate, error) {
	metadata, cancel := context.WithTimeout(ctx, metadataTimeout)
	defer cancel()
	state := State{CurrentVersion: version.Version}
	release, err := findRelease(metadata, client, version.Version)
	if err != nil {
		state.fail(err)
		return state, nil, err
	}
	if release == nil {
		state.Phase, state.Message = "current", "已是当前更新通道的最新版本"
	} else {
		state.Phase, state.LatestVersion, state.Message = "available", release.Version, "发现新版本，可下载更新"
	}
	return state, release, nil
}

type proxyUnavailableError struct{ message string }

func (e *proxyUnavailableError) Error() string { return e.message }

// Run only accepts fixed operations. URLs and destinations come from the
// verified repository response and the current private profile.
func Run(configPath string, args []string, output io.Writer) int {
	enc := json.NewEncoder(output)
	state := State{CurrentVersion: version.Version}
	emit := func() { _ = enc.Encode(state) }
	fail := func(err error) int {
		var unavailable *proxyUnavailableError
		if len(args) == 1 && args[0] == "check" && errors.As(err, &unavailable) {
			state.Phase, state.Message, state.Retryable = "waiting", err.Error(), true
			emit()
			return 0
		}
		message := err.Error()
		if cause := errors.Unwrap(err); cause != nil {
			message += "; cause=" + cause.Error()
		}
		_ = diagnostics.New(filepath.Dir(configPath)).Record("warn", "app-update", message)
		state.fail(err)
		emit()
		return 1
	}
	if len(args) != 1 || (args[0] != "check" && args[0] != "download") {
		return fail(errors.New("更新操作无效"))
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	client := updateClient(configPath)
	defer client.CloseIdleConnections()
	state.Phase, state.Message = "checking", "正在检查更新"
	emit()
	var c *candidate
	var err error
	state, c, err = checkRelease(ctx, client)
	if err != nil {
		return fail(err)
	}
	if c == nil || args[0] == "check" {
		emit()
		return 0
	}
	if runtime.GOOS == "linux" {
		return fail(errors.New("Linux 版本使用系统安装包更新，请从发布页面下载新版 .deb"))
	}
	localName := "Cage.dmg"
	if runtime.GOOS == "windows" {
		localName = "Cage-setup.exe"
	}
	state, err = fetchUpdate(ctx, client, configPath, *c, localName, state, func(next State) { _ = enc.Encode(next) })
	if err != nil {
		return fail(err)
	}
	emit()
	return 0
}

// fetchUpdate downloads what changed since this version when the release has
// a patch from it (only Windows releases do), else the full installer. Only a
// patch that cannot be used gives way to the installer, which is several
// times its size. After any other failure, such as a lost connection, the
// update fails and keeps what it downloaded for the next attempt.
func fetchUpdate(ctx context.Context, client *http.Client, configPath string, c candidate, localName string, state State, report func(State)) (State, error) {
	if c.Patch.URL != "" && c.Updater.URL != "" {
		patched, err := fetchPatch(ctx, client, configPath, c, state, report)
		var unusable *unusablePatchError
		if !errors.As(err, &unusable) {
			return patched, err
		}
		_ = diagnostics.New(filepath.Dir(configPath)).Record("info", "app-update", "patch not used, downloading the installer: "+err.Error())
	}
	return fetchArchive(ctx, client, configPath, c, localName, state, report)
}

func fetchArchive(ctx context.Context, client *http.Client, configPath string, c candidate, localName string, state State, report func(State)) (State, error) {
	metadata, cancel := context.WithTimeout(ctx, metadataTimeout)
	digest, err := releaseDigest(metadata, client, c)
	cancel()
	if err != nil {
		return state, err
	}
	job, err := updateJob(configPath, "download-resume")
	if err != nil {
		return state, err
	}
	archive := filepath.Join(job, localName)
	state.Phase, state.Message, state.TotalBytes = "downloading", "正在下载更新", c.Archive.Size
	report(state)
	err = download(ctx, client, c.Archive, digest, archive, func(n int64) {
		state.ReceivedBytes, state.Message = n, "正在下载更新"
		report(state)
	}, func() {
		state.Message = "连接中断，正在从已下载的位置继续"
		report(state)
	})
	if err != nil {
		return state, err
	}
	// Only now does what a patch left beside it go.
	_ = os.RemoveAll(filepath.Join(filepath.Dir(job), patchJob))
	state.Phase, state.Message, state.ArchivePath, state.SHA256 = "downloaded", "下载摘要已校验，正在验证应用", archive, digest
	return state, nil
}

// updateJob is a download task directory: download-resume for the full
// installer, download-patch for a patch. One stable directory lets an
// interrupted transfer continue after a retry or an App restart. Both hold a
// Cage-setup.exe, and download clears the unfinished ones of another release,
// so the two never share one. The native App removes the one it installed
// from.
func updateJob(configPath, name string) (string, error) {
	directory := filepath.Join(filepath.Dir(configPath), "updates")
	if err := host.EnsurePrivateDir(directory); err != nil {
		return "", errors.New("无法创建私有更新目录")
	}
	if st, e := os.Lstat(directory); e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("更新目录必须是私有普通目录")
	}
	job := filepath.Join(directory, name)
	if err := host.EnsurePrivateDir(job); err != nil {
		return "", errors.New("无法创建更新下载任务")
	}
	if st, e := os.Lstat(job); e != nil || !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return "", errors.New("更新下载任务必须是私有普通目录")
	}
	return job, nil
}

func managedClient(ctx context.Context, configPath string) (*http.Client, error) {
	cfg, err := cage.Load(configPath)
	if err != nil {
		return nil, usererror.Notice("下载更新需要代理节点", "原因是还没有可用的代理节点", "在网络与代理中选择节点", nil)
	}
	profile := filepath.Dir(configPath)
	p, err := managedproxy.Applied(profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil {
		return nil, &proxyUnavailableError{"Cage lite 所选代理尚未应用"}
	}
	if !managedproxy.Running(ctx, profile, p) {
		return nil, &proxyUnavailableError{"Cage lite 所选代理未运行"}
	}
	egress, err := cage.NewEgress(cfg)
	if err != nil {
		return nil, errors.New("更新代理配置无效")
	}
	return updateHTTPClient(&http.Transport{Proxy: nil, DialContext: egress.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 10 * time.Second}), nil
}

// relayClient goes through the 前置 of the applied route alone, as Cage's
// Ferry sign-in does: the hop before the exit, reached from this computer.
// errNoRelay when the route has no 前置 or no proxy is applied and running.
func relayClient(ctx context.Context, configPath string) (*http.Client, error) {
	cfg, err := cage.Load(configPath)
	if err != nil {
		return nil, errNoRelay
	}
	profile := filepath.Dir(configPath)
	p, err := managedproxy.Applied(profile, cfg.ProxyURL, cfg.ProxyRevision)
	if err != nil || !managedproxy.Running(ctx, profile, p) {
		return nil, errNoRelay
	}
	active := func(group string) string {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		return managedproxy.ActiveMember(ctx, profile, group)
	}
	endpoint, ok, err := p.RelayEndpoint(active)
	if err != nil || !ok {
		return nil, errNoRelay
	}
	cfg.ProxyURL = endpoint
	egress, err := cage.NewEgress(cfg)
	if err != nil {
		return nil, errNoRelay
	}
	return updateHTTPClient(&http.Transport{Proxy: nil, DialContext: egress.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: 30 * time.Second, IdleConnTimeout: 10 * time.Second}), nil
}

func allowedURL(u *url.URL, redirect bool) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	switch u.Hostname() {
	case "api.github.com":
		path := strings.TrimPrefix(u.Path, "/repos/"+repository+"/")
		if path == u.Path {
			return false
		}
		return path == "releases"
	case "github.com":
		if u.Path == "/"+repository+"/releases/latest/download/"+catalog.ManifestName {
			return true
		}
		return strings.HasPrefix(u.Path, "/"+repository+"/releases/download/") && !strings.Contains(u.Path, "/../")
	case "release-assets.githubusercontent.com", "objects.githubusercontent.com":
		return redirect
	}
	return false
}

// notFoundError is a 404 of the update source.
type notFoundError struct{ error }

func (e *notFoundError) Unwrap() error { return e.error }

// mismatchError is content other than what the release published: its size
// or digest differs, and what was downloaded of it was discarded.
type mismatchError struct{ error }

func (e *mismatchError) Unwrap() error { return e.error }

// refusedError is an answer that asking again does not change.
type refusedError struct{ error }

func (e *refusedError) Unwrap() error { return e.error }

// noResumeError refuses the rest of a file (416), as a proxy or cache on the
// way that cannot serve part of one does. The whole file may still come.
type noResumeError struct{ error }

func (e *noResumeError) Unwrap() error { return e.error }

// blockedError is a download's own path that cannot be replaced: another
// program holds the file there, or it is not a file.
type blockedError struct{ error }

func (e *blockedError) Unwrap() error { return e.error }

// transientError marks failures that a later attempt can continue from.
type transientError struct{ error }

func (e *transientError) Unwrap() error { return e.error }

func request(ctx context.Context, client *http.Client, raw string) (*http.Response, error) {
	return requestFrom(ctx, client, raw, 0)
}

// requestFrom asks for the bytes after offset. A source that ignores the range
// answers 200 with the whole file, which the caller must handle.
func requestFrom(ctx context.Context, client *http.Client, raw string, offset int64) (*http.Response, error) {
	u, err := url.Parse(raw)
	if err != nil || !allowedURL(u, false) {
		return nil, errors.New("更新地址不属于 Cage lite 的受信发布源")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", raw, nil)
	if err != nil {
		return nil, errors.New("更新请求无效")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if u.Hostname() == "api.github.com" {
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return nil, errors.New("更新下载已取消")
		}
		var unavailable *networkUnavailableError
		if errors.As(err, &unavailable) {
			return nil, &transientError{unavailable}
		}
		return nil, &transientError{usererror.Wrap("连接应用更新源", errors.Join(ctx.Err(), err), "请检查主机网络与系统代理。更新先走前置（如有），再走主机网络，最后走整条代理链。恢复网络后可重新检测更新。")}
	}
	if resp.StatusCode != http.StatusOK && !(offset > 0 && resp.StatusCode == http.StatusPartialContent) {
		resp.Body.Close()
		switch resp.StatusCode {
		case 404:
			if strings.Contains(u.Path, "/compare/") {
				return nil, errors.New("当前构建提交未被源码仓库收录，无法核对提交关系")
			}
			return nil, &notFoundError{downloadFailure("原因是更新源找不到这个版本的安装包（HTTP 404）", "稍后检查更新")}
		case 403, 429:
			return nil, updateSourceError(resp, time.Now())
		default:
			err := downloadFailure(fmt.Sprintf("原因是更新源返回 HTTP %d", resp.StatusCode), "稍后重试更新")
			switch status := resp.StatusCode; {
			case status >= 500, status == http.StatusRequestTimeout, status == http.StatusMisdirectedRequest, status == http.StatusTooEarly:
				// About this moment or this connection.
				return nil, &transientError{err}
			case status == http.StatusProxyAuthRequired:
				// Only a proxy asks for this: it says nothing about the file.
				return nil, err
			case status == http.StatusRequestedRangeNotSatisfiable && offset > 0:
				err = &noResumeError{err}
			}
			return nil, &refusedError{err}
		}
	}
	return resp, nil
}

func limitedBody(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return nil, errors.New("更新信息超过允许大小")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("更新信息下载中断或超过允许大小")
	}
	return b, nil
}

func findRelease(ctx context.Context, client *http.Client, current string) (*candidate, error) {
	releases, err := publishedReleases(ctx, client, current)
	if err != nil {
		return nil, err
	}
	return catalog.Select(releases, current, runtime.GOOS, runtime.GOARCH)
}

// publishedReleases reads the latest release's manifest (catalog.ManifestName)
// and falls back to the releases API only where it has none: a latest
// release from before 0.2.3, or a manifest that does not read as one. A
// prerelease build follows the API's full list, which has prereleases too.
func publishedReleases(ctx context.Context, client *http.Client, current string) ([]release, error) {
	if semver.Prerelease("v"+current) == "" {
		resp, err := request(ctx, client, catalog.LatestManifestURL)
		var missing *notFoundError
		switch {
		case err == nil:
			b, err := limitedBody(resp, maxMetadata)
			if err != nil {
				return nil, err
			}
			var latest release
			if json.Unmarshal(b, &latest) == nil && latest.Tag != "" {
				return []release{latest}, nil
			}
		case !errors.As(err, &missing):
			return nil, err
		}
	}
	resp, err := request(ctx, client, releasesURL)
	if err != nil {
		return nil, err
	}
	b, err := limitedBody(resp, maxMetadata)
	if err != nil {
		return nil, err
	}
	var releases []release
	if json.Unmarshal(b, &releases) != nil {
		return nil, errors.New("更新源返回了无效的版本信息")
	}
	return releases, nil
}

func releaseDigest(ctx context.Context, client *http.Client, c candidate) (string, error) {
	if c.Checksums.URL == "" {
		return c.SHA256(nil)
	}
	u, err := url.Parse(c.Checksums.URL)
	if err != nil || u.Hostname() != "github.com" || !strings.HasPrefix(u.Path, "/"+repository+"/releases/download/v"+c.Version+"/") {
		return "", errors.New("校验清单不属于同一发行版本")
	}
	resp, err := request(ctx, client, c.Checksums.URL)
	if err != nil {
		return "", err
	}
	b, err := limitedBody(resp, 64<<10)
	if err != nil {
		return "", err
	}
	return c.SHA256(b)
}

// download continues a partial file of the same digest and retries dropped
// connections from the bytes already stored, or once from the start when the
// source refuses to continue. Only a complete file whose size and SHA-256
// match is moved to path.
func download(ctx context.Context, client *http.Client, a asset, digest, path string, progress func(int64), retrying func()) error {
	if a.Size <= 0 || a.Size > maxArchive {
		return errors.New("发行包大小无效或超过 2 GiB")
	}
	if _, err := catalog.DigestValue("sha256:" + digest); err != nil {
		return err
	}
	partial := path + "." + digest[:16] + ".part"
	// Another release's, not the patch's when this is its update installer.
	if entries, err := os.ReadDir(filepath.Dir(path)); err == nil {
		for _, entry := range entries {
			other := filepath.Join(filepath.Dir(path), entry.Name())
			if strings.HasPrefix(other, path+".") && strings.HasSuffix(other, ".part") && other != partial {
				_ = os.Remove(other)
			}
		}
	}
	if verifiedArchive(path, a.Size, digest) {
		progress(a.Size)
		return ctx.Err()
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return &blockedError{errors.New("上一次下载的安装包仍在使用，请稍后重试")}
	}
	hash := sha256.New()
	var f *os.File
	var offset int64
	if st, err := os.Lstat(partial); err == nil && st.Mode().IsRegular() && st.Size() <= a.Size {
		if f, err = os.OpenFile(partial, os.O_RDWR, 0600); err == nil {
			if offset, err = io.Copy(hash, f); err != nil || offset != st.Size() {
				f.Close()
				f = nil
			}
		}
	}
	if f == nil {
		_ = os.Remove(partial)
		var err error
		if f, err = os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600); err != nil {
			err = errors.New("无法创建私有更新文件")
			// A file there is the unfinished download, held for now: a later
			// attempt continues it.
			if st, statErr := os.Lstat(partial); statErr == nil && st.Mode().IsRegular() {
				return err
			}
			return &blockedError{err}
		}
		offset = 0
		hash.Reset()
	}
	discard := false
	defer func() {
		f.Close()
		if discard {
			os.Remove(partial)
		}
	}()
	if err := host.ProtectFile(partial); err != nil {
		discard = true
		return errors.New("无法保护更新文件")
	}
	restart := func() error {
		offset = 0
		hash.Reset()
		if err := f.Truncate(0); err != nil {
			return err
		}
		_, err := f.Seek(0, io.SeekStart)
		return err
	}
	if offset > 0 {
		progress(offset)
	}
	var last error
	startedOver := false
	for attempt := 0; offset < a.Size; attempt++ {
		if attempt >= downloadAttempts {
			return last
		}
		if attempt > 0 {
			retrying()
			select {
			case <-ctx.Done():
				return errors.New("更新下载已取消")
			case <-time.After(downloadBackoff):
			}
		}
		// The watchdog bounds silence, not the transfer: a slow but moving
		// download may take as long as it needs.
		attemptCtx, cancel := context.WithCancel(ctx)
		watchdog := time.AfterFunc(downloadStall, cancel)
		resp, err := requestFrom(attemptCtx, client, a.URL, offset)
		var noResume *noResumeError
		if !startedOver && errors.As(err, &noResume) {
			// Every retry would ask for the same rest of the file. Once only:
			// a source that also drops connections could go on forever.
			startedOver = true
			if err := restart(); err != nil {
				watchdog.Stop()
				cancel()
				discard = true
				return err
			}
			progress(0)
			watchdog.Reset(downloadStall)
			resp, err = requestFrom(attemptCtx, client, a.URL, 0)
		}
		if err == nil {
			expected := a.Size
			if resp.StatusCode == http.StatusPartialContent {
				expected = a.Size - offset
				if !strings.HasPrefix(resp.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", offset)) {
					err = errors.New("更新源返回了错误的续传位置")
				}
			} else if offset > 0 {
				err = restart()
			}
			if err == nil && resp.ContentLength > 0 && resp.ContentLength != expected {
				err = &mismatchError{errors.New("发行包大小与发布信息不一致")}
			}
			if err != nil {
				resp.Body.Close()
				watchdog.Stop()
				cancel()
				discard = true
				return err
			}
			w := &progressWriter{writer: io.MultiWriter(f, hash), total: offset, notify: func(n int64) {
				watchdog.Reset(downloadStall)
				progress(n)
			}}
			var n int64
			n, err = io.Copy(w, io.LimitReader(resp.Body, a.Size-offset+1))
			resp.Body.Close()
			offset += n
			if err != nil || offset < a.Size {
				err = &transientError{downloadFailure("原因是下载中断或大小不符", "重试更新")}
			}
		}
		stalled := attemptCtx.Err() != nil
		watchdog.Stop()
		cancel()
		if ctx.Err() != nil {
			return errors.New("更新下载已取消")
		}
		if offset > a.Size {
			discard = true
			return &mismatchError{downloadFailure("原因是下载中断或大小不符", "重试更新")}
		}
		var transient *transientError
		if err != nil && !stalled && !errors.As(err, &transient) {
			return err
		}
		if stalled && err != nil {
			err = downloadFailure("原因是长时间没有收到数据（已下载的部分保留，重试时续传）", "重试更新")
		}
		last = err
	}
	if offset != a.Size || hex.EncodeToString(hash.Sum(nil)) != digest {
		discard = true
		return &mismatchError{downloadFailure("原因是安装包 SHA-256 校验不符（已丢弃）", "重试更新")}
	}
	if err := f.Sync(); err != nil {
		return errors.New("无法保存更新文件")
	}
	if err := f.Close(); err != nil {
		return errors.New("无法保存更新文件")
	}
	if err := os.Rename(partial, path); err != nil {
		return errors.New("无法保存更新文件")
	}
	progress(offset)
	return nil
}

// A CLI invocation can end after verification but before installation (for
// example, while a task is running). Rehash the cached archive on retry.
func verifiedArchive(path string, size int64, digest string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size || host.CheckPrivateFile(path) != nil {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, size+1))
	return err == nil && n == size && hex.EncodeToString(hash.Sum(nil)) == digest
}

type progressWriter struct {
	writer io.Writer
	notify func(int64)
	total  int64
	last   time.Time
}

func (w *progressWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	w.total += int64(n)
	if n > 0 && time.Since(w.last) >= 250*time.Millisecond {
		w.last = time.Now()
		w.notify(w.total)
	}
	return n, err
}

// downloadFailure is a failed update download in three parts
// (notes/failure-text-audit-2026-11-28.md U5): the current version was not
// touched, so it is a warning without 「仍在用」.
func downloadFailure(reason, next string) error {
	return usererror.Fail("下载更新", reason, next, nil).WithLevel(usererror.LevelWarn)
}
