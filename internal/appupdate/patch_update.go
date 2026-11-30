package appupdate

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/patch"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

// stageName is the patched folder in the patch's download task directory
// (patchJob); the native App passes it to the update installer and removes
// it with that directory.
const (
	stageName = "stage"
	patchJob  = "download-patch"
	// patchSkip names the release whose patch did not apply here: its next
	// attempts go straight to the full installer.
	patchSkip = "patch-skip.txt"
)

const installIdentity = "io.github.lee-xeo.claude-cage"

// installedFolder is the program folder this backend runs from
// (<folder>\resources\cage.exe), when it is one the installer made.
var installedFolder = func() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	folder := filepath.Dir(filepath.Dir(exe))
	identity, err := os.ReadFile(filepath.Join(folder, "Cage.install-id"))
	if err != nil || strings.TrimSpace(string(identity)) != installIdentity {
		return "", errors.New("not a folder the installer made")
	}
	return folder, nil
}

// fetchPatch downloads the patch from this version and the release's update
// installer, and builds the new program folder from the installed one. The
// state it returns names the update installer as the archive and the folder
// as the stage; the native App verifies the installer as it does the full one.
func fetchPatch(ctx context.Context, client *http.Client, configPath string, c candidate, state State, report func(State)) (State, error) {
	folder, err := installedFolder()
	if err != nil {
		return state, err
	}
	skip := filepath.Join(filepath.Dir(configPath), "updates", patchSkip)
	if data, err := os.ReadFile(skip); err == nil && strings.TrimSpace(string(data)) == c.Version {
		return state, errors.New("the patch of this release did not apply here before")
	}
	metadata, cancel := context.WithTimeout(ctx, metadataTimeout)
	patchDigest, updaterDigest, err := patchDigests(metadata, client, c)
	cancel()
	if err != nil {
		return state, err
	}
	job, err := updateJob(configPath, patchJob)
	if err != nil {
		return state, err
	}
	stage := filepath.Join(job, stageName)
	if err := os.RemoveAll(stage); err != nil {
		return state, err
	}
	archive := filepath.Join(job, "Cage-patch.zip")
	updater := filepath.Join(job, "Cage-setup.exe")
	state.Phase, state.Message, state.TotalBytes = "downloading", "正在下载更新", c.Patch.Size+c.Updater.Size
	report(state)
	retrying := func() {
		state.Message = "连接中断，正在从已下载的位置继续"
		report(state)
	}
	if err := download(ctx, client, c.Patch, patchDigest, archive, func(n int64) {
		state.ReceivedBytes, state.Message = n, "正在下载更新"
		report(state)
	}, retrying); err != nil {
		return state, err
	}
	if err := download(ctx, client, c.Updater, updaterDigest, updater, func(n int64) {
		state.ReceivedBytes, state.Message = c.Patch.Size+n, "正在下载更新"
		report(state)
	}, retrying); err != nil {
		return state, err
	}
	state.Phase, state.Message = "verifying", "正在生成更新文件"
	report(state)
	err = patch.Apply(ctx, archive, folder, stage, version.Version, c.Version, nil)
	_ = os.Remove(archive)
	if err != nil {
		_ = os.Remove(updater)
		// Its digest was right: the same patch fails the same way again.
		if ctx.Err() == nil {
			_ = os.WriteFile(skip, []byte(c.Version), 0o600)
		}
		return state, err
	}
	state.Phase, state.Message, state.ArchivePath, state.SHA256, state.StagePath = "downloaded", "下载摘要已校验，正在验证应用", updater, updaterDigest, stage
	return state, nil
}

// patchDigests are the SHA-256 of the patch and of the update installer,
// read like the installer's (releaseDigest).
func patchDigests(ctx context.Context, client *http.Client, c candidate) (string, string, error) {
	var sums []byte
	if c.Checksums.URL != "" {
		u, err := url.Parse(c.Checksums.URL)
		if err != nil || u.Hostname() != "github.com" || !strings.HasPrefix(u.Path, "/"+repository+"/releases/download/v"+c.Version+"/") {
			return "", "", errors.New("校验清单不属于同一发行版本")
		}
		resp, err := request(ctx, client, c.Checksums.URL)
		if err != nil {
			return "", "", err
		}
		if sums, err = limitedBody(resp, 64<<10); err != nil {
			return "", "", err
		}
	}
	patchDigest, err := c.AssetSHA256(c.Patch, sums)
	if err != nil {
		return "", "", err
	}
	updaterDigest, err := c.AssetSHA256(c.Updater, sums)
	return patchDigest, updaterDigest, err
}
