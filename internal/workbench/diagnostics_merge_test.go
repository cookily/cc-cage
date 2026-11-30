package workbench

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
)

func diagnosticContents(t *testing.T, data []byte) map[string]string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]string{}
	for _, file := range reader.File {
		input, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(input)
		input.Close()
		if err != nil {
			t.Fatal(err)
		}
		result[file.Name] = string(content)
	}
	return result
}

func TestDiagnosticExportsIncludeSeparateDesktopLog(t *testing.T) {
	profile := t.TempDir()
	desktop := filepath.Join(profile, "desktop-entry")
	if err := diagnostics.New(profile).Record("error", "controller", "workload-sentinel"); err != nil {
		t.Fatal(err)
	}
	if err := diagnostics.New(desktop).Record("error", "frontend", "frontend-sentinel password=private-secret"); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "offline.zip")
	if err := ExportDiagnostics(filepath.Join(profile, "config.json"), output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	contents := diagnosticContents(t, data)
	if !strings.Contains(contents["logs/events.jsonl"], "workload-sentinel") || !strings.Contains(contents["desktop/logs/events.jsonl"], "frontend-sentinel") {
		t.Fatal("offline export omitted one log owner")
	}
	if strings.Contains(contents["desktop/logs/events.jsonl"], "private-secret") {
		t.Fatal("desktop diagnostic secret was not redacted")
	}
	var workload bytes.Buffer
	if err := diagnostics.New(profile).Export(&workload, "test", nil, "offline"); err != nil {
		t.Fatal(err)
	}
	s := &Server{profile: desktop}
	response := &http.Response{Body: io.NopCloser(bytes.NewReader(workload.Bytes())), Header: make(http.Header), Request: &http.Request{URL: &url.URL{Path: "/api/diagnostics/export"}}}
	if err := s.addDesktopDiagnosticResponse(response); err != nil {
		t.Fatal(err)
	}
	combined, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.ContentLength != int64(len(combined)) || !strings.Contains(diagnosticContents(t, combined)["desktop/logs/events.jsonl"], "frontend-sentinel") {
		t.Fatal("gateway export omitted desktop errors or returned the old content length")
	}
}

// An installed environment has a Lima instance folder. 0.2.4 put its logs in
// the workload bundle, and merging the desktop log then refused the whole
// bundle: every export failed, offline and through the desktop gateway.
func TestDiagnosticExportKeepsLimaLogsWithDesktopLog(t *testing.T) {
	profile := t.TempDir()
	instance := filepath.Join(profile, "state", "lima", limaRoleBase)
	if err := os.MkdirAll(instance, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(instance, "ha.stderr.log"), []byte("lima-sentinel\n"), 0600); err != nil {
		t.Fatal(err)
	}
	desktop := filepath.Join(profile, "desktop-entry")
	if err := diagnostics.New(desktop).Record("error", "frontend", "frontend-sentinel"); err != nil {
		t.Fatal(err)
	}
	check := func(contents map[string]string, path string) {
		t.Helper()
		if !strings.Contains(contents["lima/base-building/ha.stderr.log"], "lima-sentinel") || contents["lima/base-building/state.json"] == "" {
			t.Fatalf("%s export dropped the Lima files: %v", path, contents)
		}
		if !strings.Contains(contents["desktop/logs/events.jsonl"], "frontend-sentinel") {
			t.Fatalf("%s export dropped the desktop log", path)
		}
	}
	output := filepath.Join(t.TempDir(), "offline.zip")
	if err := ExportDiagnostics(filepath.Join(profile, "config.json"), output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	check(diagnosticContents(t, data), "offline")

	var workload bytes.Buffer
	if err := diagnostics.New(profile).Export(&workload, "test", nil, "running", limaDiagnostics(profile)...); err != nil {
		t.Fatal(err)
	}
	s := &Server{profile: desktop}
	response := &http.Response{Body: io.NopCloser(bytes.NewReader(workload.Bytes())), Header: make(http.Header), Request: &http.Request{URL: &url.URL{Path: "/api/diagnostics/export"}}}
	if err := s.addDesktopDiagnosticResponse(response); err != nil {
		t.Fatal(err)
	}
	combined, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	check(diagnosticContents(t, combined), "gateway")
}

func TestDiagnosticMergeRejectsPathsOutsideFixedExport(t *testing.T) {
	for _, name := range []string{"../outside", "logs/../../outside.jsonl", `logs/..\outside.jsonl`, "project.json",
		"lima/other/ha.stderr.log", "lima/environment/lima.yaml", "lima/environment/../serial.log", "lima/environment/sub/serial.log", "lima/state.json"} {
		var input bytes.Buffer
		writer := zip.NewWriter(&input)
		file, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = file.Write([]byte("untrusted"))
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := diagnosticBundleWithDesktop(input.Bytes(), t.TempDir()); err == nil {
			t.Fatalf("untrusted ZIP entry accepted: %q", name)
		}
	}
}

type failingDiagnosticBody struct{}

func (failingDiagnosticBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func (failingDiagnosticBody) Close() error             { return nil }

// A link that drops mid-body stays a connection failure (502 in the
// gateway); only a bundle the merge refuses is reported with its reason.
func TestDiagnosticMergeErrorsKeepLinkFailuresSeparate(t *testing.T) {
	s := &Server{profile: t.TempDir()}
	request := &http.Request{URL: &url.URL{Path: "/api/diagnostics/export"}}
	err := s.addDesktopDiagnosticResponse(&http.Response{Body: failingDiagnosticBody{}, Header: make(http.Header), Request: request})
	var merge diagnosticMergeError
	if err == nil || errors.As(err, &merge) {
		t.Fatalf("read failure = %v, want a plain error", err)
	}
	err = s.addDesktopDiagnosticResponse(&http.Response{Body: io.NopCloser(strings.NewReader("not a zip")), Header: make(http.Header), Request: request})
	if !errors.As(err, &merge) {
		t.Fatalf("invalid bundle = %v, want a merge error", err)
	}
}
