// Package patch builds and applies Cage lite's Windows update patches
// (user, 2026-12-01: an update downloads what changed, not the 400 MB
// installer).
//
// A patch takes one release's installed program folder to the next's. It is
// a zip of patch.json and data members:
//   - patch.json lists every file of the new folder (path, size, SHA-256),
//     Cage.install-files.json included.
//   - A file whose content the old folder has is copied from it.
//   - Any other file is a zstd frame, compressed against the old file of the
//     same path (zstd "patch-from": the old file is a raw dictionary) when
//     there is one.
//
// Applying a patch builds the new folder in a stage directory and checks
// every file against patch.json; the release's signed update installer
// then installs that stage the way the full installer installs its payload.
// The patch itself is trusted through its release digest, like the
// installer. Any failure leaves the full installer to the caller.
package patch

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/klauspost/compress/zstd"
)

// Format is the version of patch.json this package writes and reads.
const Format = 1

// ManifestName is a programs folder's list of its files. The packaged folder
// has the one its build wrote. The installer writes its own in the installed
// folder (installation-files.ps1, prepare): with a byte order mark, with
// Uninstall.exe, and without sizes. So the list itself is never a base, and
// an installed folder's list differs from the release's.
const ManifestName = "Cage.install-files.json"

var byteOrderMark = []byte("\xef\xbb\xbf")

const indexName = "patch.json"

// Limits for what a patch may hold, against a damaged or hostile file even
// though its digest comes from the release.
const (
	maxFiles    = 20000
	maxFileSize = 2 << 30
	maxIndex    = 16 << 20
	// The window covers the largest old file used as a base.
	maxWindow = 1 << 30
)

// File is one entry of Cage.install-files.json.
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Manifest is Cage.install-files.json.
type Manifest struct {
	Version int    `json:"version"`
	Files   []File `json:"files"`
}

// Entry is a file of the new folder.
type Entry struct {
	File
	// Data names the zip member holding the file; empty when the old folder
	// has the same content.
	Data string `json:"data,omitempty"`
	// Base is the old file Data was compressed against, BaseSHA256 its
	// content: a different one makes the patch not apply here.
	Base       string `json:"base,omitempty"`
	BaseSHA256 string `json:"base_sha256,omitempty"`
}

// Index is patch.json.
type Index struct {
	Format int     `json:"format"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Files  []Entry `json:"files"`
}

// ReadManifest reads the Cage.install-files.json of a packaged or an
// installed folder.
func ReadManifest(dir string) (Manifest, error) {
	var m Manifest
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return m, err
	}
	if len(data) > maxIndex {
		return m, errors.New("file list too large")
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, byteOrderMark), &m); err != nil {
		return m, fmt.Errorf("file list unreadable: %w", err)
	}
	for _, f := range m.Files {
		if err := checkFile(f); err != nil {
			return m, err
		}
	}
	return m, nil
}

func checkFile(f File) error {
	if !cleanPath(f.Path) || f.Size < 0 || f.Size > maxFileSize {
		return fmt.Errorf("invalid file list entry %q", f.Path)
	}
	if b, err := hex.DecodeString(f.SHA256); err != nil || len(b) != sha256.Size || strings.ToLower(f.SHA256) != f.SHA256 {
		return fmt.Errorf("invalid file list digest for %q", f.Path)
	}
	return nil
}

// cleanPath accepts a relative, slash-separated path that stays inside the
// folder: no root, drive, "..", backslash or empty element.
func cleanPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\\:\x00") || path.IsAbs(p) || path.Clean(p) != p || p == "." {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// Stats say what a built patch holds.
type Stats struct {
	Files, Copied, Patched, Whole int
	Bytes                         int64
}

// Build writes the patch from the installed folder oldDir (release from) to
// newDir (release to). Both folders carry their Cage.install-files.json.
func Build(oldDir, newDir, from, to string, out io.Writer) (Stats, error) {
	var stats Stats
	oldManifest, err := ReadManifest(oldDir)
	if err != nil {
		return stats, fmt.Errorf("earlier release: %w", err)
	}
	newManifest, err := ReadManifest(newDir)
	if err != nil {
		return stats, fmt.Errorf("this release: %w", err)
	}
	oldByHash := map[string]bool{}
	oldByPath := map[string]File{}
	for _, f := range oldManifest.Files {
		oldByHash[f.SHA256] = true
		oldByPath[f.Path] = f
	}
	// The new list goes in whole (see ManifestName), whatever a list says.
	delete(oldByPath, ManifestName)
	manifestHash, manifestSize, err := hashFile(filepath.Join(newDir, ManifestName))
	if err != nil {
		return stats, err
	}
	files := append([]File{}, newManifest.Files...)
	files = append(files, File{Path: ManifestName, Size: manifestSize, SHA256: manifestHash})
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	z := zip.NewWriter(out)
	index := Index{Format: Format, From: from, To: to}
	for i, f := range files {
		if err := checkFile(f); err != nil {
			return stats, err
		}
		if i > 0 && strings.EqualFold(files[i-1].Path, f.Path) {
			return stats, fmt.Errorf("file listed twice: %q", f.Path)
		}
		// Lists before 0.2.4 carry no sizes: every new file is read, which
		// also checks the folder against its list.
		sum, size, err := hashFile(filepath.Join(newDir, filepath.FromSlash(f.Path)))
		if err != nil {
			return stats, err
		}
		if sum != f.SHA256 || f.Size != 0 && f.Size != size {
			return stats, fmt.Errorf("file differs from its list in this release: %q", f.Path)
		}
		f.Size = size
		entry := Entry{File: f}
		if oldByHash[f.SHA256] && f.Path != ManifestName {
			stats.Copied++
			index.Files = append(index.Files, entry)
			continue
		}
		content, err := os.ReadFile(filepath.Join(newDir, filepath.FromSlash(f.Path)))
		if err != nil {
			return stats, err
		}
		if sum := sha256.Sum256(content); hex.EncodeToString(sum[:]) != f.SHA256 || int64(len(content)) != f.Size {
			return stats, fmt.Errorf("file differs from its list in this release: %q", f.Path)
		}
		var base []byte
		if old, ok := oldByPath[f.Path]; ok {
			if base, err = os.ReadFile(filepath.Join(oldDir, filepath.FromSlash(f.Path))); err != nil {
				return stats, err
			}
			if len(base) > maxWindow {
				return stats, fmt.Errorf("earlier file too large to patch from: %q", f.Path)
			}
			if sum := sha256.Sum256(base); hex.EncodeToString(sum[:]) != old.SHA256 {
				return stats, fmt.Errorf("file differs from its list in the earlier release: %q", f.Path)
			}
			entry.Base, entry.BaseSHA256 = f.Path, old.SHA256
			stats.Patched++
		} else {
			stats.Whole++
		}
		entry.Data = fmt.Sprintf("data/%d", len(index.Files))
		w, err := z.CreateHeader(&zip.FileHeader{Name: entry.Data, Method: zip.Store})
		if err != nil {
			return stats, err
		}
		n, err := compress(w, content, base)
		if err != nil {
			return stats, fmt.Errorf("%s: %w", f.Path, err)
		}
		stats.Bytes += n
		index.Files = append(index.Files, entry)
	}
	stats.Files = len(index.Files)
	data, err := json.Marshal(index)
	if err != nil {
		return stats, err
	}
	w, err := z.CreateHeader(&zip.FileHeader{Name: indexName, Method: zip.Deflate})
	if err != nil {
		return stats, err
	}
	if _, err := w.Write(data); err != nil {
		return stats, err
	}
	return stats, z.Close()
}

func window(n int) int {
	w := zstd.MinWindowSize
	for w < n && w < maxWindow {
		w <<= 1
	}
	return w
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func compress(w io.Writer, content, base []byte) (int64, error) {
	counter := &countingWriter{w: w}
	options := []zstd.EOption{zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1),
		zstd.WithWindowSize(window(max(len(content), len(base)))), zstd.WithZeroFrames(true)}
	if len(base) > 0 {
		options = append(options, zstd.WithEncoderDictRaw(0, base))
	}
	enc, err := zstd.NewWriter(counter, options...)
	if err != nil {
		return 0, err
	}
	if _, err := enc.Write(content); err != nil {
		enc.Close()
		return 0, err
	}
	if err := enc.Close(); err != nil {
		return 0, err
	}
	return counter.n, nil
}

// ErrNotApplicable means the patch is not for this installation: another
// version, or a folder whose files differ from its own list.
var ErrNotApplicable = errors.New("patch does not apply to this installation")

// Apply builds the new folder in stageDir (which must not exist) from the
// patch at archive and the installed folder installDir of release from.
// Every file is checked against patch.json; on any error stageDir is removed.
func Apply(ctx context.Context, archive, installDir, stageDir, from, to string, progress func(done, total int)) (returned error) {
	z, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer z.Close()
	members := map[string]*zip.File{}
	for _, f := range z.File {
		members[f.Name] = f
	}
	index, err := readIndex(members[indexName])
	if err != nil {
		return err
	}
	if index.Format != Format || index.From != from || index.To != to {
		return ErrNotApplicable
	}
	installed, err := ReadManifest(installDir)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotApplicable, err)
	}
	byHash := map[string]File{}
	for _, f := range installed.Files {
		byHash[f.SHA256] = f
	}
	if err := os.Mkdir(stageDir, 0o700); err != nil {
		return err
	}
	defer func() {
		if returned != nil {
			os.RemoveAll(stageDir)
		}
	}()
	seen := map[string]bool{}
	for i, e := range index.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := checkFile(e.File); err != nil {
			return err
		}
		if seen[strings.ToLower(e.Path)] {
			return fmt.Errorf("patch lists %q twice", e.Path)
		}
		seen[strings.ToLower(e.Path)] = true
		target := filepath.Join(stageDir, filepath.FromSlash(e.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if e.Data == "" {
			old, ok := byHash[e.SHA256]
			if !ok {
				return fmt.Errorf("%w: no installed file has the content of %q", ErrNotApplicable, e.Path)
			}
			err = copyChecked(filepath.Join(installDir, filepath.FromSlash(old.Path)), target, e.File)
		} else {
			err = decodeChecked(members[e.Data], installDir, target, e)
		}
		if err != nil {
			return err
		}
		if progress != nil {
			progress(i+1, len(index.Files))
		}
	}
	if !seen[strings.ToLower(ManifestName)] {
		return errors.New("patch has no file list")
	}
	return nil
}

func readIndex(f *zip.File) (Index, error) {
	var index Index
	if f == nil || f.UncompressedSize64 > maxIndex {
		return index, errors.New("patch has no valid patch.json")
	}
	r, err := f.Open()
	if err != nil {
		return index, err
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxIndex+1))
	if err != nil {
		return index, err
	}
	if err := json.Unmarshal(data, &index); err != nil || len(index.Files) == 0 || len(index.Files) > maxFiles {
		return index, errors.New("patch.json is invalid")
	}
	return index, nil
}

// checkedWriter writes the file and fails as soon as it is longer than f, or
// at the end when its size or digest differ.
type checkedWriter struct {
	out  *os.File
	hash io.Writer
	sum  func() string
	n    int64
	want File
}

func newChecked(target string, want File) (*checkedWriter, error) {
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	return &checkedWriter{out: out, hash: h, sum: func() string { return hex.EncodeToString(h.Sum(nil)) }, want: want}, nil
}

var errTooLong = errors.New("patched file longer than listed")

func (c *checkedWriter) Write(p []byte) (int, error) {
	if c.n+int64(len(p)) > c.want.Size {
		return 0, fmt.Errorf("%w: %q", errTooLong, c.want.Path)
	}
	c.hash.Write(p)
	n, err := c.out.Write(p)
	c.n += int64(n)
	return n, err
}

func (c *checkedWriter) finish() error {
	if err := c.out.Close(); err != nil {
		return err
	}
	if c.n != c.want.Size || c.sum() != c.want.SHA256 {
		return fmt.Errorf("patched file differs from its list: %q", c.want.Path)
	}
	return nil
}

func copyChecked(source, target string, want File) error {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrNotApplicable, err)
	}
	defer in.Close()
	w, err := newChecked(target, want)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, in); err != nil {
		w.out.Close()
		return fmt.Errorf("%w: %v", ErrNotApplicable, err)
	}
	if err := w.finish(); err != nil {
		return fmt.Errorf("%w: %v", ErrNotApplicable, err)
	}
	return nil
}

func decodeChecked(member *zip.File, installDir, target string, e Entry) error {
	if member == nil || member.Method != zip.Store {
		return fmt.Errorf("patch has no data for %q", e.Path)
	}
	var base []byte
	if e.Base != "" {
		if !cleanPath(e.Base) {
			return fmt.Errorf("invalid patch entry %q", e.Path)
		}
		var err error
		if base, err = os.ReadFile(filepath.Join(installDir, filepath.FromSlash(e.Base))); err != nil {
			return fmt.Errorf("%w: %v", ErrNotApplicable, err)
		}
		if sum := sha256.Sum256(base); len(base) > maxWindow || hex.EncodeToString(sum[:]) != e.BaseSHA256 {
			return fmt.Errorf("%w: %q is not the one this patch starts from", ErrNotApplicable, e.Base)
		}
	}
	r, err := member.Open()
	if err != nil {
		return err
	}
	defer r.Close()
	options := []zstd.DOption{zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxWindow),
		// The checked writer stops a file longer than listed; the memory
		// bound only has to admit the window.
		zstd.WithDecoderMaxMemory(2 * maxWindow), zstd.WithDecoderLowmem(true)}
	if len(base) > 0 {
		options = append(options, zstd.WithDecoderDictRaw(0, base))
	}
	dec, err := zstd.NewReader(r, options...)
	if err != nil {
		return err
	}
	defer dec.Close()
	w, err := newChecked(target, e.File)
	if err != nil {
		return err
	}
	if _, err := io.Copy(w, dec); err != nil {
		w.out.Close()
		if errors.Is(err, errTooLong) {
			return err
		}
		return fmt.Errorf("patch data for %q cannot be decoded: %w", e.Path, err)
	}
	return w.finish()
}
