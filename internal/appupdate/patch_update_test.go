package appupdate

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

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
	if got, _ := os.ReadFile(filepath.Join(job, "Cage-patch.zip")); !bytes.Equal(got, archive.Bytes()) {
		t.Fatal("the patch was not kept for an App restart before the installation")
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

// patchRelease is a release with a patch from this version, its update
// installer and its full installer, and the installation it updates. It
// serves the release's files, by name.
type patchRelease struct {
	candidate
	configPath string
	installed  string
	program    string
	content    map[string][]byte
	// fail, when set for a file, replaces its answer.
	fail     map[string]func(r *http.Request, rest []byte) (*http.Response, error)
	requests map[string][]string // each request's Range header
}

func newPatchRelease(t *testing.T) *patchRelease {
	t.Helper()
	from, to := version.Version, "99.0.0"
	program := strings.Repeat("program ", 2000)
	p := &patchRelease{configPath: filepath.Join(t.TempDir(), "config.json"), program: program + to,
		content: map[string][]byte{}, fail: map[string]func(*http.Request, []byte) (*http.Response, error){}, requests: map[string][]string{}}
	p.installed = writeProgramFolder(t, map[string]string{"Cage.install-id": installIdentity, "Cage.exe": program + from})
	var archive bytes.Buffer
	newDir := writeProgramFolder(t, map[string]string{"Cage.install-id": installIdentity, "Cage.exe": p.program})
	if _, err := patch.Build(p.installed, newDir, from, to, &archive); err != nil {
		t.Fatal(err)
	}
	asset := func(name string, body []byte) catalog.Asset {
		p.content[name] = body
		sum := sha256.Sum256(body)
		return catalog.Asset{Name: name, URL: "https://github.com/" + repository + "/releases/download/v" + to + "/" + name, Size: int64(len(body)), Digest: "sha256:" + hex.EncodeToString(sum[:]), State: "uploaded"}
	}
	p.candidate = candidate{Version: to,
		Patch:   asset(catalog.PatchName(to, from), archive.Bytes()),
		Updater: asset(catalog.UpdaterName(to), []byte(strings.Repeat("MZ update installer ", 20))),
		Archive: asset("Cage-"+to+"-windows-amd64-setup.exe", []byte(strings.Repeat("MZ full installer ", 20))),
	}
	previous, attempts, backoff, stall := installedFolder, downloadAttempts, downloadBackoff, downloadStall
	t.Cleanup(func() {
		installedFolder, downloadAttempts, downloadBackoff, downloadStall = previous, attempts, backoff, stall
	})
	installedFolder = func() (string, error) { return p.installed, nil }
	downloadAttempts, downloadBackoff = 2, 0
	return p
}

func (p *patchRelease) RoundTrip(r *http.Request) (*http.Response, error) {
	name := path.Base(r.URL.Path)
	header := r.Header.Get("Range")
	p.requests[name] = append(p.requests[name], header)
	offset, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(header, "bytes="), "-"))
	rest := p.content[name][offset:]
	if fail := p.fail[name]; fail != nil {
		return fail(r, rest)
	}
	return p.answer(r, rest, bytes.NewReader(rest)), nil
}

func (p *patchRelease) answer(r *http.Request, rest []byte, body io.Reader) *http.Response {
	resp := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(body), ContentLength: int64(len(rest)), Request: r}
	if header := r.Header.Get("Range"); header != "" {
		size := len(p.content[path.Base(r.URL.Path)])
		resp.StatusCode = 206
		resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", size-len(rest), size-1, size))
	}
	return resp
}

// drops answers with the first n bytes, then the connection is lost.
func (p *patchRelease) drops(n int) func(*http.Request, []byte) (*http.Response, error) {
	return func(r *http.Request, rest []byte) (*http.Response, error) {
		return p.answer(r, rest, &cutBody{Reader: bytes.NewReader(rest[:min(n, len(rest))])}), nil
	}
}

func (p *patchRelease) status(code int) func(*http.Request, []byte) (*http.Response, error) {
	return func(r *http.Request, _ []byte) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: http.Header{"Retry-After": {"60"}}, Body: http.NoBody, Request: r}, nil
	}
}

// answers is an HTTP status with these headers and no content.
func (p *patchRelease) answers(code int, header http.Header) func(*http.Request, []byte) (*http.Response, error) {
	return func(r *http.Request, _ []byte) (*http.Response, error) {
		return &http.Response{StatusCode: code, Header: header.Clone(), Body: http.NoBody, Request: r}, nil
	}
}

func (p *patchRelease) update(ctx context.Context) (State, error) {
	return fetchUpdate(ctx, &http.Client{Transport: p}, p.configPath, p.candidate, "Cage-setup.exe", State{}, func(State) {})
}

func (p *patchRelease) job(name string) string {
	return filepath.Join(filepath.Dir(p.configPath), "updates", name)
}

// patched checks that state is the patched folder beside the update installer.
func (p *patchRelease) patched(t *testing.T, state State) {
	t.Helper()
	if state.Phase != "downloaded" || state.ArchivePath != filepath.Join(p.job(patchJob), "Cage-setup.exe") || state.StagePath != filepath.Join(p.job(patchJob), stageName) {
		t.Fatalf("not the patch: %+v", state)
	}
	if got, _ := os.ReadFile(filepath.Join(state.StagePath, "Cage.exe")); string(got) != p.program {
		t.Fatal("the patched folder does not hold the new program")
	}
	if got, _ := os.ReadFile(state.ArchivePath); !bytes.Equal(got, p.content[p.Updater.Name]) {
		t.Fatal("the archive is not the update installer")
	}
}

// Losing the connection must not turn a patch into the much larger full
// installer: the update fails, and the next attempt continues the download.
func TestInterruptedPatchIsContinuedNotReplaced(t *testing.T) {
	const got = 100 // bytes each attempt receives
	for name, fail := range map[string]func(t *testing.T, p *patchRelease) func(*http.Request, []byte) (*http.Response, error){
		"connection lost": func(_ *testing.T, p *patchRelease) func(*http.Request, []byte) (*http.Response, error) {
			return p.drops(got)
		},
		"stalled": func(_ *testing.T, p *patchRelease) func(*http.Request, []byte) (*http.Response, error) {
			downloadStall = 20 * time.Millisecond
			return func(r *http.Request, rest []byte) (*http.Response, error) {
				return p.answer(r, rest, &cutBody{Reader: bytes.NewReader(rest[:got]), hang: r.Context()}), nil
			}
		},
		"lost, then HTTP 503": func(_ *testing.T, p *patchRelease) func(*http.Request, []byte) (*http.Response, error) {
			return func(r *http.Request, rest []byte) (*http.Response, error) {
				if r.Header.Get("Range") == "" {
					return p.drops(2*got)(r, rest)
				}
				return p.status(503)(r, rest)
			}
		},
		"lost, then HTTP 429": func(_ *testing.T, p *patchRelease) func(*http.Request, []byte) (*http.Response, error) {
			return func(r *http.Request, rest []byte) (*http.Response, error) {
				if r.Header.Get("Range") == "" {
					return p.drops(2*got)(r, rest)
				}
				return p.status(429)(r, rest)
			}
		},
		"lost, then no connection": func(_ *testing.T, p *patchRelease) func(*http.Request, []byte) (*http.Response, error) {
			return func(r *http.Request, rest []byte) (*http.Response, error) {
				if r.Header.Get("Range") == "" {
					return p.drops(2*got)(r, rest)
				}
				return nil, &networkUnavailableError{errors.New("no proxy")}
			}
		},
	} {
		for _, what := range []string{"patch", "update installer"} {
			t.Run(name+"/"+what, func(t *testing.T) {
				p := newPatchRelease(t)
				failing := p.Patch.Name
				if what != "patch" {
					failing = p.Updater.Name
				}
				p.fail[failing] = fail(t, p)
				if state, err := p.update(context.Background()); err == nil {
					t.Fatalf("an interrupted download passed: %+v", state)
				}
				if n := len(p.requests[p.Archive.Name]); n != 0 {
					t.Fatalf("%d requests for the full installer", n)
				}
				delete(p.fail, failing)
				clear(p.requests)
				state, err := p.update(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				p.patched(t, state)
				want := map[string][]string{failing: {"bytes=200-"}}
				if what == "patch" {
					want[p.Updater.Name] = []string{""}
				}
				if !reflect.DeepEqual(p.requests, want) {
					t.Fatalf("requests %q, want %q", p.requests, want)
				}
			})
		}
	}
}

// full checks that state is the verified full installer.
func (p *patchRelease) full(t *testing.T, state State, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if state.Phase != "downloaded" || state.ArchivePath != filepath.Join(p.job("download-resume"), "Cage-setup.exe") || state.StagePath != "" {
		t.Fatalf("not the full installer: %+v", state)
	}
	if got, _ := os.ReadFile(state.ArchivePath); !bytes.Equal(got, p.content[p.Archive.Name]) {
		t.Fatal("the archive is not the full installer")
	}
}

// withChecksums adds the release's SHA256SUMS.
func (p *patchRelease) withChecksums() {
	p.Checksums = catalog.Asset{Name: "SHA256SUMS", URL: strings.TrimSuffix(p.Patch.URL, p.Patch.Name) + "SHA256SUMS", Size: 1000}
	var sums strings.Builder
	for _, a := range []catalog.Asset{p.Patch, p.Updater, p.Archive} {
		fmt.Fprintf(&sums, "%s  %s\n", strings.TrimPrefix(a.Digest, "sha256:"), a.Name)
	}
	p.content["SHA256SUMS"] = []byte(sums.String())
}

// A refusal that stays must not fail every later update: as with a 404, the
// full installer is used.
func TestRefusedPatchGivesWayToTheFullInstaller(t *testing.T) {
	for _, code := range []int{304, 400, 401, 403, 404, 410, 416, 451} {
		for name, prepare := range map[string]func(p *patchRelease){
			"patch":            func(p *patchRelease) { p.fail[p.Patch.Name] = p.answers(code, nil) },
			"update installer": func(p *patchRelease) { p.fail[p.Updater.Name] = p.answers(code, nil) },
			"rest of the patch": func(p *patchRelease) {
				// After a 416, the patch first starts over once.
				downloadAttempts = 3
				p.fail[p.Patch.Name] = func(r *http.Request, rest []byte) (*http.Response, error) {
					if r.Header.Get("Range") == "" {
						return p.drops(100)(r, rest)
					}
					return p.answers(code, nil)(r, rest)
				}
			},
		} {
			t.Run(fmt.Sprintf("%d/%s", code, name), func(t *testing.T) {
				p := newPatchRelease(t)
				prepare(p)
				state, err := p.update(context.Background())
				p.full(t, state, err)
			})
		}
	}
}

// An answer about the moment, the connection, a rate limit or a proxy's own
// sign-in keeps the patch, and what was downloaded of it.
func TestTemporaryAnswersKeepThePatch(t *testing.T) {
	for name, answer := range map[string]struct {
		code   int
		header http.Header
	}{
		"407": {407, nil}, "408": {408, nil}, "421": {421, nil}, "425": {425, nil}, "429": {429, nil},
		"500": {500, nil}, "502": {502, nil}, "503": {503, nil}, "504": {504, nil}, "511": {511, nil},
		"403 with a retry time":   {403, http.Header{"Retry-After": {"60"}}},
		"403 over the rate limit": {403, http.Header{"X-Ratelimit-Remaining": {"0"}}},
	} {
		for _, what := range []string{"patch", "update installer", "checksums"} {
			t.Run(name+"/"+what, func(t *testing.T) {
				p := newPatchRelease(t)
				failing, want := "SHA256SUMS", []string{""}
				if what == "checksums" {
					p.withChecksums()
				} else {
					want = []string{"bytes=100-"}
					if failing = p.Patch.Name; what != "patch" {
						failing = p.Updater.Name
					}
				}
				p.fail[failing] = func(r *http.Request, rest []byte) (*http.Response, error) {
					if what != "checksums" && r.Header.Get("Range") == "" {
						return p.drops(100)(r, rest)
					}
					return p.answers(answer.code, answer.header)(r, rest)
				}
				if state, err := p.update(context.Background()); err == nil {
					t.Fatalf("passed: %+v", state)
				}
				if n := len(p.requests[p.Archive.Name]); n != 0 {
					t.Fatalf("%d requests for the full installer", n)
				}
				delete(p.fail, failing)
				clear(p.requests)
				state, err := p.update(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				p.patched(t, state)
				if got := p.requests[failing]; !reflect.DeepEqual(got, want) {
					t.Fatalf("requests %q, want %q", got, want)
				}
			})
		}
	}
}

// A timeout the source reports is like a dropped connection or a 5xx: the
// same update asks again.
func TestReportedTimeoutsAreAskedAgain(t *testing.T) {
	for _, code := range []int{408, 421, 425, 503} {
		p := newPatchRelease(t)
		p.fail[p.Patch.Name] = func(r *http.Request, rest []byte) (*http.Response, error) {
			delete(p.fail, p.Patch.Name)
			return p.answers(code, nil)(r, rest)
		}
		state, err := p.update(context.Background())
		if err != nil {
			t.Fatalf("HTTP %d: %v", code, err)
		}
		p.patched(t, state)
	}
}

// Where everything is refused, as a proxy can do, the full installer is too:
// the update fails as before, and later its patch continues.
func TestPatchContinuesAfterEverythingWasRefused(t *testing.T) {
	for _, code := range []int{401, 403, 451} {
		p := newPatchRelease(t)
		p.fail[p.Patch.Name] = p.drops(50)
		if _, err := p.update(context.Background()); err == nil || len(p.requests[p.Archive.Name]) != 0 {
			t.Fatalf("err=%v, requests %q", err, p.requests)
		}
		for _, name := range []string{p.Patch.Name, p.Updater.Name, p.Archive.Name} {
			p.fail[name] = p.answers(code, nil)
		}
		if _, err := p.update(context.Background()); err == nil || !strings.Contains(err.Error(), strconv.Itoa(code)) {
			t.Fatalf("HTTP %d: %v", code, err)
		}
		clear(p.fail)
		clear(p.requests)
		state, err := p.update(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		p.patched(t, state)
		if want := map[string][]string{p.Patch.Name: {"bytes=100-"}, p.Updater.Name: {""}}; !reflect.DeepEqual(p.requests, want) {
			t.Fatalf("HTTP %d: requests %q, want %q", code, p.requests, want)
		}
	}
}

// Something that stays where the patch or its installer belongs: the full
// installer has its own folder. A folder of that name stands in for a file
// another program holds.
func TestPatchPathThatCannotBeReplacedGivesWayToTheFullInstaller(t *testing.T) {
	for name, file := range map[string]func(p *patchRelease) string{
		"patch":            func(*patchRelease) string { return "Cage-patch.zip" },
		"update installer": func(*patchRelease) string { return "Cage-setup.exe" },
		"unfinished patch": func(p *patchRelease) string {
			return "Cage-patch.zip." + strings.TrimPrefix(p.Patch.Digest, "sha256:")[:16] + ".part"
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPatchRelease(t)
			if err := os.MkdirAll(filepath.Join(p.job(patchJob), file(p), "held"), 0o700); err != nil {
				t.Fatal(err)
			}
			state, err := p.update(context.Background())
			p.full(t, state, err)
		})
	}
	t.Run("download folder", func(t *testing.T) {
		p := newPatchRelease(t)
		if err := os.MkdirAll(filepath.Dir(p.job(patchJob)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p.job(patchJob), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		state, err := p.update(context.Background())
		p.full(t, state, err)
	})
}

func TestInterruptedChecksumsDoNotReplaceThePatch(t *testing.T) {
	p := newPatchRelease(t)
	p.Checksums = catalog.Asset{Name: "SHA256SUMS", URL: strings.TrimSuffix(p.Patch.URL, p.Patch.Name) + "SHA256SUMS", Size: 100}
	p.fail["SHA256SUMS"] = func(*http.Request, []byte) (*http.Response, error) { return nil, errors.New("connection lost") }
	if _, err := p.update(context.Background()); err == nil || len(p.requests) != 1 || len(p.requests["SHA256SUMS"]) != 1 {
		t.Fatalf("err=%v, requests %q", err, p.requests)
	}
}

// A cancelled update starts nothing else, and keeps what it has.
func TestCancelledPatchDownloadStartsNoInstaller(t *testing.T) {
	p := newPatchRelease(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p.fail[p.Patch.Name] = func(r *http.Request, rest []byte) (*http.Response, error) {
		cancel()
		return p.answer(r, rest, &cutBody{Reader: bytes.NewReader(rest[:100])}), nil
	}
	if _, err := p.update(ctx); err == nil || !strings.Contains(err.Error(), "已取消") {
		t.Fatal(err)
	}
	if n := len(p.requests[p.Archive.Name]); n != 0 {
		t.Fatalf("%d requests for the full installer", n)
	}
}

// Only a patch that cannot be used gives way to the full installer, and what
// it left goes only once that installer is downloaded and verified.
func TestUnusablePatchGivesWayToTheFullInstaller(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, p *patchRelease){
		"patch not in the release":     func(_ *testing.T, p *patchRelease) { p.fail[p.Patch.Name] = p.status(404) },
		"installer not in the release": func(_ *testing.T, p *patchRelease) { p.fail[p.Updater.Name] = p.status(404) },
		"wrong digest": func(_ *testing.T, p *patchRelease) {
			p.content[p.Patch.Name] = bytes.Repeat([]byte("x"), int(p.Patch.Size))
		},
		"wrong size": func(_ *testing.T, p *patchRelease) {
			p.content[p.Patch.Name] = p.content[p.Patch.Name][:100]
		},
		"longer than published": func(_ *testing.T, p *patchRelease) {
			p.fail[p.Patch.Name] = func(r *http.Request, rest []byte) (*http.Response, error) {
				resp := p.answer(r, rest, bytes.NewReader(append(bytes.Clone(rest), 'x')))
				resp.ContentLength = -1
				return resp, nil
			}
		},
		"not in the checksums": func(_ *testing.T, p *patchRelease) {
			p.Checksums = catalog.Asset{Name: "SHA256SUMS", URL: strings.TrimSuffix(p.Patch.URL, p.Patch.Name) + "SHA256SUMS", Size: 100}
			p.content["SHA256SUMS"] = []byte(strings.TrimPrefix(p.Archive.Digest, "sha256:") + "  " + p.Archive.Name + "\n")
		},
		"another installation": func(t *testing.T, p *patchRelease) {
			if err := os.WriteFile(filepath.Join(p.installed, "Cage.exe"), []byte("changed"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"not an installation": func(_ *testing.T, p *patchRelease) {
			installedFolder = func() (string, error) { return "", errors.New("not a folder the installer made") }
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPatchRelease(t)
			prepare(t, p)
			left := filepath.Join(p.job(patchJob), "left by the patch")
			if err := os.MkdirAll(filepath.Dir(left), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(left, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			kept := func(when string) {
				t.Helper()
				if _, err := os.Stat(left); err != nil {
					t.Fatalf("the patch folder went %s: %v", when, err)
				}
			}
			// The full installer is interrupted, then has another digest.
			p.fail[p.Archive.Name] = p.drops(50)
			if _, err := p.update(context.Background()); err == nil || len(p.requests[p.Archive.Name]) != 2 {
				t.Fatalf("err=%v, requests %q", err, p.requests)
			}
			kept("before the full installer was downloaded")
			full := p.content[p.Archive.Name]
			p.content[p.Archive.Name] = bytes.Repeat([]byte("x"), len(full))
			delete(p.fail, p.Archive.Name)
			if _, err := p.update(context.Background()); err == nil {
				t.Fatal("a full installer with another digest passed")
			}
			kept("before the full installer was verified")
			p.content[p.Archive.Name] = full
			state, err := p.update(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if state.ArchivePath != filepath.Join(p.job("download-resume"), "Cage-setup.exe") || state.StagePath != "" {
				t.Fatalf("not the full installer: %+v", state)
			}
			if got, _ := os.ReadFile(state.ArchivePath); !bytes.Equal(got, full) {
				t.Fatal("the archive is not the full installer")
			}
			if _, err := os.Stat(p.job(patchJob)); !os.IsNotExist(err) {
				t.Fatal("the patch folder stayed after the full installer was verified")
			}
		})
	}
}

// The App can restart between the download and the installation. The patch is
// checked again and applied again to the installation as it is now; only a
// download that does not check out is fetched again.
func TestVerifiedPatchIsUsedAgainAfterARestart(t *testing.T) {
	p := newPatchRelease(t)
	state, err := p.update(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p.patched(t, state)
	tampered := func(name string, size int) func() {
		return func() {
			if err := os.WriteFile(filepath.Join(p.job(patchJob), name), bytes.Repeat([]byte("x"), size), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name   string
		change func()
		want   map[string][]string
	}{
		{"unchanged", func() {}, map[string][]string{}},
		{"folder changed", tampered(filepath.Join(stageName, "Cage.exe"), len(p.program)), map[string][]string{}},
		{"patch changed", tampered("Cage-patch.zip", int(p.Patch.Size)), map[string][]string{p.Patch.Name: {""}}},
		{"installer changed", tampered("Cage-setup.exe", int(p.Updater.Size)), map[string][]string{p.Updater.Name: {""}}},
	} {
		tc.change()
		clear(p.requests)
		state, err := p.update(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		p.patched(t, state)
		if !reflect.DeepEqual(p.requests, tc.want) {
			t.Fatalf("%s: requests %q, want %q", tc.name, p.requests, tc.want)
		}
	}
	// The installation changed meanwhile: the folder built before is not
	// used, the full installer is.
	if err := os.WriteFile(filepath.Join(p.installed, "Cage.exe"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, err = p.update(context.Background()); err != nil || state.StagePath != "" {
		t.Fatalf("err=%v, %+v", err, state)
	}
}
