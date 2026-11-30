package patch

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// writeRelease writes a programs folder with its Cage.install-files.json.
func writeRelease(t *testing.T, files map[string]string, sizes bool) string {
	t.Helper()
	dir := t.TempDir()
	var m Manifest
	m.Version = 1
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		content := files[name]
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		f := File{Path: name, SHA256: hex.EncodeToString(sum[:])}
		if sizes {
			f.Size = int64(len(content))
		}
		m.Files = append(m.Files, f)
	}
	data, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(dir, ManifestName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func buildPatch(t *testing.T, oldDir, newDir string) string {
	t.Helper()
	var b bytes.Buffer
	if _, err := Build(oldDir, newDir, "0.2.5", "0.2.6", &b); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "patch.zip")
	if err := os.WriteFile(file, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func sameTree(t *testing.T, got, want string) {
	t.Helper()
	read := func(root string) map[string]string {
		out := map[string]string{}
		filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				data, _ := os.ReadFile(p)
				rel, _ := filepath.Rel(root, p)
				out[filepath.ToSlash(rel)] = string(data)
			}
			return err
		})
		return out
	}
	a, b := read(got), read(want)
	if len(a) != len(b) {
		t.Fatalf("%d files staged, %d in the release", len(a), len(b))
	}
	for name, content := range b {
		if a[name] != content {
			t.Fatalf("%s differs", name)
		}
	}
}

var (
	big     = strings.Repeat("Cage lite program bytes 0123456789. ", 4000)
	oldTree = map[string]string{
		"Cage.exe":                  big + "version 0.2.5",
		"resources/cage.exe":        "backend " + big,
		"resources/runtime/wv2.exe": strings.Repeat("webview ", 1000),
		"README.txt":                "old readme",
		"resources/gone.txt":        "removed in 0.2.6",
	}
	newTree = map[string]string{
		"Cage.exe":                  big + "version 0.2.6",
		"resources/cage.exe":        "backend " + big + " more",
		"resources/runtime/wv2.exe": strings.Repeat("webview ", 1000),
		"README.txt":                "old readme",
		"resources/moved/readme":    "old readme",
		"resources/new.txt":         "added in 0.2.6",
	}
)

func TestPatchRebuildsTheNewFolderExactly(t *testing.T) {
	for _, sizes := range []bool{true, false} {
		oldDir, newDir := writeRelease(t, oldTree, sizes), writeRelease(t, newTree, true)
		var b bytes.Buffer
		stats, err := Build(oldDir, newDir, "0.2.5", "0.2.6", &b)
		if err != nil {
			t.Fatal(err)
		}
		// Unchanged and moved files are copied; changed ones and the list
		// are patched against the old file of that path; the new one whole.
		if stats.Copied != 3 || stats.Patched != 3 || stats.Whole != 1 || stats.Files != 7 {
			t.Fatalf("%+v", stats)
		}
		if b.Len() > len(big)/4 {
			t.Fatalf("patch of %d bytes for a few changed bytes", b.Len())
		}
		file := filepath.Join(t.TempDir(), "patch.zip")
		os.WriteFile(file, b.Bytes(), 0o600)
		stage := filepath.Join(t.TempDir(), "stage")
		var done, total int
		if err := Apply(context.Background(), file, oldDir, stage, "0.2.5", "0.2.6", func(d, n int) { done, total = d, n }); err != nil {
			t.Fatal(err)
		}
		if done != 7 || total != 7 {
			t.Fatalf("progress %d/%d", done, total)
		}
		sameTree(t, stage, newDir)
	}
}

func TestPatchRefusesAnotherInstallation(t *testing.T) {
	oldDir, newDir := writeRelease(t, oldTree, true), writeRelease(t, newTree, true)
	file := buildPatch(t, oldDir, newDir)
	stage := func() string { return filepath.Join(t.TempDir(), "stage") }
	// Another version.
	if err := Apply(context.Background(), file, oldDir, stage(), "0.2.4", "0.2.6", nil); !errors.Is(err, ErrNotApplicable) {
		t.Fatalf("other version: %v", err)
	}
	// A changed base file: the patched result does not match; the stage goes.
	if err := os.WriteFile(filepath.Join(oldDir, "Cage.exe"), []byte(big+"version 0.2.5 (modified)"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := stage()
	if err := Apply(context.Background(), file, oldDir, dir, "0.2.5", "0.2.6", nil); err == nil {
		t.Fatal("a modified base file was accepted")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("the stage was left behind")
	}
	// A copied file that is missing.
	oldDir = writeRelease(t, oldTree, true)
	os.Remove(filepath.Join(oldDir, "README.txt"))
	if err := Apply(context.Background(), file, oldDir, stage(), "0.2.5", "0.2.6", nil); !errors.Is(err, ErrNotApplicable) {
		t.Fatalf("missing file: %v", err)
	}
}

func TestPatchEntriesStayInsideTheStage(t *testing.T) {
	for _, bad := range []string{"../escape.txt", "/abs.txt", "C:/x.txt", `a\b.txt`, "a/../../b", "a//b", "./a"} {
		if cleanPath(bad) {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, good := range []string{"Cage.exe", "resources/runtime/wv2.exe"} {
		if !cleanPath(good) {
			t.Errorf("refused %q", good)
		}
	}
	// A patch naming a path outside the stage is refused before writing.
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create(indexName)
	sum := sha256.Sum256([]byte("x"))
	json.NewEncoder(w).Encode(Index{Format: Format, From: "0.2.5", To: "0.2.6", Files: []Entry{{File: File{Path: "../escape.txt", Size: 1, SHA256: hex.EncodeToString(sum[:])}, Data: "data/0"}}})
	z.Close()
	file := filepath.Join(t.TempDir(), "patch.zip")
	os.WriteFile(file, b.Bytes(), 0o600)
	root := t.TempDir()
	if err := Apply(context.Background(), file, writeRelease(t, oldTree, true), filepath.Join(root, "stage"), "0.2.5", "0.2.6", nil); err == nil {
		t.Fatal("escaping path accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "escape.txt")); !os.IsNotExist(err) {
		t.Fatal("wrote outside the stage")
	}
}

func TestPatchStopsAFileLongerThanListed(t *testing.T) {
	oldDir, newDir := writeRelease(t, oldTree, true), writeRelease(t, newTree, true)
	var b bytes.Buffer
	if _, err := Build(oldDir, newDir, "0.2.5", "0.2.6", &b); err != nil {
		t.Fatal(err)
	}
	// Rewrite patch.json with a smaller size for the new file.
	r, _ := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	var out bytes.Buffer
	z := zip.NewWriter(&out)
	for _, f := range r.File {
		rc, _ := f.Open()
		data := new(bytes.Buffer)
		data.ReadFrom(rc)
		rc.Close()
		if f.Name == indexName {
			var index Index
			json.Unmarshal(data.Bytes(), &index)
			for i := range index.Files {
				if index.Files[i].Path == "resources/new.txt" {
					index.Files[i].Size = 3
				}
			}
			data.Reset()
			json.NewEncoder(data).Encode(index)
		}
		w, _ := z.CreateHeader(&zip.FileHeader{Name: f.Name, Method: f.Method})
		w.Write(data.Bytes())
	}
	z.Close()
	file := filepath.Join(t.TempDir(), "patch.zip")
	os.WriteFile(file, out.Bytes(), 0o600)
	if err := Apply(context.Background(), file, oldDir, filepath.Join(t.TempDir(), "stage"), "0.2.5", "0.2.6", nil); !errors.Is(err, errTooLong) {
		t.Fatalf("over-long file: %v", err)
	}
}
