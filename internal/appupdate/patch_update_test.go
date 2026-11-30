package appupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/catalog"
	"github.com/Lee-xeo/Claude-Cage/internal/appupdate/patch"
	"github.com/Lee-xeo/Claude-Cage/internal/version"
)

func windowsRelease(v string, assets ...string) release {
	r := release{Tag: "v" + v}
	for _, name := range assets {
		r.Assets = append(r.Assets, asset{Name: name, URL: "https://github.com/" + repository + "/releases/download/v" + v + "/" + name, Size: 3, Digest: "sha256:" + strings.Repeat("a", 64), State: "uploaded"})
	}
	return r
}

// The patch from the running version and the update installer are picked
// together, or not at all.
func TestWindowsCandidateCarriesThePatchFromThisVersion(t *testing.T) {
	setup := "Cage-0.2.6-windows-amd64-setup.exe"
	for _, tc := range []struct {
		name   string
		assets []string
		patch  bool
	}{
		{"both", []string{setup, catalog.PatchName("0.2.6", "0.2.5"), catalog.UpdaterName("0.2.6")}, true},
		{"another version's patch", []string{setup, catalog.PatchName("0.2.6", "0.2.4"), catalog.UpdaterName("0.2.6")}, false},
		{"no installer for it", []string{setup, catalog.PatchName("0.2.6", "0.2.5")}, false},
		{"none", []string{setup}, false},
	} {
		c, err := catalog.Select([]release{windowsRelease("0.2.6", tc.assets...)}, "0.2.5", "windows", "amd64")
		if err != nil || c == nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got := c.Patch.URL != "" && c.Updater.URL != ""; got != tc.patch || !tc.patch && (c.Patch.URL != "" || c.Updater.URL != "") {
			t.Errorf("%s: patch %q updater %q", tc.name, c.Patch.Name, c.Updater.Name)
		}
		if c.Archive.Name != setup {
			t.Errorf("%s: the full installer is still the archive", tc.name)
		}
	}
}

func writeProgramFolder(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	m := patch.Manifest{Version: 1}
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		m.Files = append(m.Files, patch.File{Path: name, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])})
	}
	data, _ := json.Marshal(m)
	os.WriteFile(filepath.Join(dir, patch.ManifestName), data, 0o600)
	return dir
}

func TestPatchUpdateStagesTheNewFolderBesideTheUpdater(t *testing.T) {
	from, to := version.Version, "99.0.0"
	program := strings.Repeat("program ", 2000)
	oldDir := writeProgramFolder(t, map[string]string{"Cage.install-id": installIdentity, "Cage.exe": program + from, "resources/cage.exe": "backend"})
	newDir := writeProgramFolder(t, map[string]string{"Cage.install-id": installIdentity, "Cage.exe": program + to, "resources/cage.exe": "backend"})
	var archive bytes.Buffer
	if _, err := patch.Build(oldDir, newDir, from, to, &archive); err != nil {
		t.Fatal(err)
	}
	updater := []byte("MZ update installer")
	asset := func(name string, body []byte) catalog.Asset {
		sum := sha256.Sum256(body)
		return catalog.Asset{Name: name, URL: "https://github.com/" + repository + "/releases/download/v" + to + "/" + name, Size: int64(len(body)), Digest: "sha256:" + hex.EncodeToString(sum[:]), State: "uploaded"}
	}
	c := candidate{Version: to, Patch: asset(catalog.PatchName(to, from), archive.Bytes()), Updater: asset(catalog.UpdaterName(to), updater)}
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		body := updater
		if strings.HasSuffix(r.URL.Path, ".zip") {
			body = archive.Bytes()
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
	})}
	previous := installedFolder
	t.Cleanup(func() { installedFolder = previous })
	installedFolder = func() (string, error) { return oldDir, nil }
	configPath := filepath.Join(t.TempDir(), "config.json")
	var phases []string
	state, err := fetchPatch(context.Background(), client, configPath, c, State{}, func(s State) { phases = append(phases, s.Phase) })
	if err != nil {
		t.Fatal(err)
	}
	job := filepath.Join(filepath.Dir(configPath), "updates", patchJob)
	if state.Phase != "downloaded" || state.ArchivePath != filepath.Join(job, "Cage-setup.exe") || state.StagePath != filepath.Join(job, stageName) {
		t.Fatalf("%+v", state)
	}
	if got, _ := os.ReadFile(state.ArchivePath); !bytes.Equal(got, updater) || state.SHA256 != strings.TrimPrefix(c.Updater.Digest, "sha256:") {
		t.Fatal("the update installer is not the archive")
	}
	if got, _ := os.ReadFile(filepath.Join(state.StagePath, "Cage.exe")); string(got) != program+to {
		t.Fatal("the stage does not hold the new program")
	}
	if _, err := os.Stat(filepath.Join(job, "Cage-patch.zip")); !os.IsNotExist(err) {
		t.Fatal("the patch stayed after staging")
	}
	if phases[len(phases)-1] != "verifying" {
		t.Fatalf("phases %v", phases)
	}

	// A partial full installer beside it is left alone.
	full := filepath.Join(filepath.Dir(configPath), "updates", "download-resume")
	os.MkdirAll(full, 0o700)
	partial := filepath.Join(full, "Cage-setup.exe."+strings.Repeat("b", 16)+".part")
	os.WriteFile(partial, []byte("300 of 400 MB"), 0o600)

	// An installation that is not the patch's old version: no stage, no
	// updater left behind, and the next attempt skips the patch.
	os.WriteFile(filepath.Join(oldDir, "Cage.exe"), []byte("changed"), 0o600)
	if _, err := fetchPatch(context.Background(), client, configPath, c, State{}, func(State) {}); err == nil {
		t.Fatal("patched a different installation")
	}
	for _, left := range []string{stageName, "Cage-setup.exe", "Cage-patch.zip"} {
		if _, err := os.Stat(filepath.Join(job, left)); !os.IsNotExist(err) {
			t.Errorf("%s left behind", left)
		}
	}
	if _, err := os.Stat(partial); err != nil {
		t.Fatal("the full installer's partial download was removed")
	}
	downloads := 0
	counting := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		downloads++
		return client.Transport.RoundTrip(r)
	})}
	if _, err := fetchPatch(context.Background(), counting, configPath, c, State{}, func(State) {}); err == nil || downloads != 0 {
		t.Fatalf("the patch that did not apply was tried again: %v, %d downloads", err, downloads)
	}
}
