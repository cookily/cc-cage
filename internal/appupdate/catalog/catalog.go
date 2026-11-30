// Package catalog selects verifiable release assets for native application updates.
package catalog

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"

	"golang.org/x/mod/semver"
)

// Cage lite publishes its own releases; upstream releases would replace it.
const Repository = "gege-tlph/Claude-Cage"
const ReleasesURL = "https://api.github.com/repos/" + Repository + "/releases?per_page=100"

// ManifestName is the file each release carries from 0.2.3 on: that release
// as the releases API lists it. Read from github.com, it does not count
// against the API's 60 requests an hour per address, which users sharing an
// address (an office, a proxy node) used up (customer report, 0.2.2).
const ManifestName = "cage-lite-release.json"
const LatestManifestURL = "https://github.com/" + Repository + "/releases/latest/download/" + ManifestName

// Releases must stay below the limit of every published App that still updates
// in place; scripts/prepare-release-assets.mjs enforces that smaller limit.
const MaxArchive = 2 << 30

type Asset struct {
	Name   string `json:"name"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	State  string `json:"state"`
}
type Release struct {
	Tag        string  `json:"tag_name"`
	Draft      bool    `json:"draft"`
	Prerelease bool    `json:"prerelease"`
	Assets     []Asset `json:"assets"`
}
type Candidate struct {
	Version   string `json:"version"`
	Archive   Asset  `json:"archive"`
	Checksums Asset  `json:"checksums"`
	// Patch and Updater are the Windows update from the running version
	// (user, 2026-12-01): the patch from it and the signed installer that
	// installs a patched folder. Either may be missing; the full installer
	// (Archive) is then used.
	Patch   Asset `json:"patch,omitempty"`
	Updater Asset `json:"updater,omitempty"`
}

// PatchName is the Windows patch of release to from release from.
func PatchName(to, from string) string {
	return "Cage-" + to + "-windows-amd64-patch-from-" + from + ".zip"
}

// UpdaterName is release version's installer of a patched folder.
func UpdaterName(version string) string {
	return "Cage-" + version + "-windows-amd64-update.exe"
}

func archiveName(version, goos, goarch string) (string, error) {
	switch {
	case goos == "darwin" && goarch == "arm64":
		return "Cage-" + version + "-macos-arm64.dmg", nil
	case goos == "darwin" && goarch == "amd64":
		return "Cage-" + version + "-macos-amd64.dmg", nil
	case goos == "windows" && goarch == "amd64":
		return "Cage-" + version + "-windows-amd64-setup.exe", nil
	// Linux uses the Debian package manager to install this asset.
	case goos == "linux" && goarch == "amd64":
		return "Cage-" + version + "-linux-amd64.deb", nil
	case goos == "android" && goarch == "arm64":
		return "Cage-" + version + "-android-arm64.apk", nil
	default:
		return "", errors.New("此平台尚无 Cage lite 应用内更新发行包")
	}
}

func Select(releases []Release, current, goos, goarch string) (*Candidate, error) {
	if _, err := archiveName(current, goos, goarch); err != nil {
		return nil, err
	}
	currentTag := "v" + current
	if !semver.IsValid(currentTag) || semver.Canonical(currentTag) != currentTag {
		return nil, errors.New("当前应用版本无效，无法安全比较更新")
	}
	var best *Candidate
	for _, r := range releases {
		if r.Draft || !strings.HasPrefix(r.Tag, "v") || !semver.IsValid(r.Tag) || semver.Canonical(r.Tag) != r.Tag || semver.Compare(r.Tag, currentTag) <= 0 {
			continue
		}
		pre := r.Prerelease || semver.Prerelease(r.Tag) != ""
		if semver.Prerelease(currentTag) == "" && pre {
			continue
		}
		v := strings.TrimPrefix(r.Tag, "v")
		if best != nil && semver.Compare(r.Tag, "v"+best.Version) <= 0 {
			continue
		}
		c := Candidate{Version: v}
		name, _ := archiveName(v, goos, goarch)
		patch, updater := "", ""
		if goos == "windows" && goarch == "amd64" {
			patch, updater = PatchName(v, current), UpdaterName(v)
		}
		for _, a := range r.Assets {
			if a.State != "uploaded" {
				continue
			}
			if a.Name == name && a.Size > 0 && a.Size <= MaxArchive {
				c.Archive = a
			}
			if patch != "" && a.Name == patch && a.Size > 0 && a.Size <= MaxArchive {
				c.Patch = a
			}
			if updater != "" && a.Name == updater && a.Size > 0 && a.Size <= MaxArchive {
				c.Updater = a
			}
			if a.Name == "SHA256SUMS" && a.Size > 0 && a.Size <= 64<<10 {
				c.Checksums = a
			}
		}
		if c.Archive.URL == "" {
			continue
		}
		base := "https://github.com/" + Repository + "/releases/download/" + r.Tag + "/"
		if c.Archive.URL != base+name || (c.Checksums.URL != "" && c.Checksums.URL != base+"SHA256SUMS") {
			continue
		}
		if c.Archive.Digest == "" && c.Checksums.URL == "" {
			continue
		}
		// A patch is used only with its installer, both from this release.
		if c.Patch.URL != base+patch || c.Updater.URL != base+updater {
			c.Patch, c.Updater = Asset{}, Asset{}
		}
		best = &c
	}
	return best, nil
}

func DigestValue(raw string) (string, error) {
	if !strings.HasPrefix(raw, "sha256:") {
		return "", errors.New("发行包缺少有效的 SHA-256 摘要")
	}
	h := strings.TrimPrefix(raw, "sha256:")
	b, err := hex.DecodeString(h)
	if err != nil || len(b) != sha256.Size {
		return "", errors.New("发行包 SHA-256 摘要无效")
	}
	return strings.ToLower(h), nil
}

func (c Candidate) SHA256(b []byte) (string, error) {
	return c.AssetSHA256(c.Archive, b)
}

// AssetSHA256 is the digest of one of the release's assets: the release's
// own (the API's digest field) and its SHA256SUMS b, which must agree when
// both exist.
func (c Candidate) AssetSHA256(a Asset, b []byte) (string, error) {
	var hash string
	if a.Digest != "" {
		var err error
		hash, err = DigestValue(a.Digest)
		if err != nil {
			return "", err
		}
	}
	if c.Checksums.URL == "" {
		if hash == "" {
			return "", errors.New("发行包缺少校验信息")
		}
		return hash, nil
	}
	found := ""
	for _, line := range strings.Split(string(b), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.TrimPrefix(fields[1], "*") != a.Name {
			continue
		}
		h, err := DigestValue("sha256:" + fields[0])
		if err != nil || found != "" {
			return "", errors.New("发行包校验清单无效或重复")
		}
		found = h
	}
	if found == "" || (hash != "" && hash != found) {
		return "", errors.New("发行包与校验清单的 SHA-256 不一致")
	}
	return found, nil
}
