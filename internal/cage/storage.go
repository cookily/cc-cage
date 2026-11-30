package cage

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Lee-xeo/Claude-Cage/internal/host"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
)

type StorageLocation struct {
	Directory      string `json:"directory"`
	Custom         bool   `json:"custom"`
	HasEnvironment bool   `json:"has_environment"`
	Backup         string `json:"backup,omitempty"`
	// Missing marks a custom directory deleted while its parent remains; the
	// location is then returned together with ErrStorageMissing.
	Missing bool `json:"missing,omitempty"`
	// Reset is the latest folder ResetStorage set an unusable storage aside in.
	Reset string `json:"reset,omitempty"`
}

// ErrStorageMissing lets a new, empty location replace one whose directory
// was deleted. A disconnected disk keeps the ordinary reconnect error.
var ErrStorageMissing = errors.New("环境存储目录已不存在")

type storageRecord struct {
	Directory string   `json:"directory"`
	ID        string   `json:"id"`
	Backups   []string `json:"backups,omitempty"`
}

const locationFile = "environment-storage.json"
const pendingFile = "environment-storage-pending.json"
const storageMarker = ".cage-storage-id"

type storageMove struct {
	Next storageRecord
	// Previous anchor is retained when the old storage is a directory.
	// If it was a link, only the link is discarded after commit.
	PreviousCustom bool
	Runtime        string            `json:",omitempty"`
	Transition     StorageTransition `json:",omitempty"`
}

func readStorageRecord(profile string) (storageRecord, error) {
	var r storageRecord
	b, err := os.ReadFile(filepath.Join(profile, locationFile))
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal(b, &r); err != nil || !filepath.IsAbs(r.Directory) || !validStorageID(r.ID) {
		return storageRecord{}, errors.New("环境存储配置损坏，请先恢复配置")
	}
	return r, nil
}

func validStorageID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}

func writeStorageJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".storage-config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return renameStorage(f.Name(), path)
}

func sameStoragePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Resolve the existing prefix too: both a new data directory and an offline
// project grant can have a final component which does not exist yet.
func StoragePhysicalPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("请选择绝对路径")
	}
	path = filepath.Clean(path)
	real, err := paths.Resolve(path)
	if err == nil {
		return real, nil
	}
	if !os.IsNotExist(err) || filepath.Dir(path) == path {
		return "", err
	}
	if _, err = os.Lstat(path); err == nil || !os.IsNotExist(err) {
		return "", errors.New("目录包含无法解析的链接")
	}
	parent, err := StoragePhysicalPath(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(path)), nil
}

func StorageContains(parent, child string) bool {
	rel, err := filepath.Rel(paths.Fold(filepath.Clean(parent)), paths.Fold(filepath.Clean(child)))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func StoragePathsOverlap(a, b string) bool {
	return StorageContains(a, b) || StorageContains(b, a)
}

// Resolve the application folder, including macOS bundles and Windows resources.
func runningApplicationDir() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	exe, err = paths.Resolve(exe)
	if err != nil {
		return "", err
	}
	dir := filepath.Dir(exe)
	for parent := dir; parent != filepath.Dir(parent); parent = filepath.Dir(parent) {
		if strings.EqualFold(filepath.Ext(parent), ".app") {
			return parent, nil
		}
	}
	if strings.EqualFold(filepath.Base(dir), "resources") {
		return filepath.Dir(dir), nil
	}
	return dir, nil
}

// StoragePrivatePaths reports every externally located copy, including old
// disks retained for recovery. The main profile itself is already private.
func StoragePrivatePaths(profile string) ([]string, error) {
	r, err := readStorageRecord(profile)
	if err != nil {
		return nil, err
	}
	private := append([]string(nil), r.Backups...)
	if r.Directory != "" {
		private = append(private, r.Directory)
	} else if _, e := os.Readlink(storageAnchor(profile)); e == nil {
		real, e := paths.Resolve(storageAnchor(profile))
		if e != nil {
			return nil, e
		}
		private = append(private, real)
	}
	// A partially copied environment must also be protected from new shares.
	b, err := os.ReadFile(filepath.Join(profile, pendingFile))
	if errors.Is(err, os.ErrNotExist) {
		return private, nil
	}
	if err != nil {
		return nil, err
	}
	var p storageMove
	if err = json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return append(private, p.Next.Directory), nil
}

func storageAnchor(profile string) string { return filepath.Join(profile, "state") }

func getStorageLocation(profile string) (StorageLocation, error) {
	r, err := readStorageRecord(profile)
	if err != nil {
		return StorageLocation{}, err
	}
	anchor := storageAnchor(profile)
	loc := StorageLocation{Directory: anchor, Custom: r.Directory != ""}
	if loc.Custom {
		loc.Directory = r.Directory
		real, err := paths.Resolve(anchor)
		target, te := paths.Resolve(filepath.Join(r.Directory, "state"))
		marker, me := os.ReadFile(filepath.Join(r.Directory, storageMarker))
		if err != nil || te != nil || me != nil || string(marker) != r.ID || !sameStoragePath(real, target) {
			if storageDeleted(anchor, r.Directory) || storageEmptied(anchor, r.Directory) {
				loc.Missing = true
				return loc, fmt.Errorf("%w：%s", ErrStorageMissing, r.Directory)
			}
			return loc, fmt.Errorf("环境存储不可用，请重新连接原磁盘：%s", r.Directory)
		}
		if err = localStorageVolume(target); err != nil {
			return loc, err
		}
	} else if _, e := os.Readlink(anchor); e == nil {
		// Older installs may have an operator-managed symlink. Keep their
		// original cache, VM identity and path resolution on ordinary starts.
		real, e := paths.Resolve(anchor)
		if e != nil {
			return loc, e
		}
		fi, e := os.Stat(real)
		if e != nil || !fi.IsDir() {
			return loc, fmt.Errorf("环境目录不可用：%s", anchor)
		}
		if _, e = os.Stat(filepath.Join(filepath.Dir(real), storageMarker)); !errors.Is(e, os.ErrNotExist) {
			return loc, errors.New("环境存储配置缺失，请恢复原有配置")
		}
		loc.Directory = real
	} else if info, err := os.Lstat(anchor); err == nil && !info.IsDir() {
		return loc, fmt.Errorf("环境目录类型异常：%s", anchor)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return loc, err
	}
	if len(r.Backups) > 0 {
		loc.Backup = r.Backups[len(r.Backups)-1]
	}
	if resets, _ := filepath.Glob(filepath.Join(profile, resetPrefix+"*")); len(resets) > 0 {
		loc.Reset = resets[len(resets)-1]
	}
	entries, err := os.ReadDir(filepath.Join(anchor, "lima"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return loc, err
	}
	for _, entry := range entries {
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), "_") {
			loc.HasEnvironment = true
			break
		}
	}
	if _, err := os.Stat(filepath.Join(profile, "windows-guest.json")); err == nil {
		loc.HasEnvironment = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return loc, err
	}
	return loc, nil
}

// storageDeleted requires the anchor to be only a link (or absent) and the
// directory's parent to still exist, so an unplugged volume is not mistaken
// for deleted data and nothing real is left behind the anchor.
func storageDeleted(anchor, directory string) bool {
	if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if parent, err := os.Stat(filepath.Dir(directory)); err != nil || !parent.IsDir() {
		return false
	}
	return storageAnchorDetached(anchor)
}

// storageEmptied reports a directory that exists again after the storage was
// deleted, for example recreated by hand, but holds no file at any depth and
// no storage marker (#453). As with a deleted one, nothing is lost by choosing
// a new location; a directory with any file in it keeps the stricter error.
func storageEmptied(anchor, directory string) bool {
	if info, err := os.Lstat(directory); err != nil || !info.IsDir() {
		return false
	}
	if !storageAnchorDetached(anchor) {
		return false
	}
	empty := true
	err := filepath.WalkDir(directory, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// Links and other non-directories count as content.
		if !entry.IsDir() {
			empty = false
			return filepath.SkipAll
		}
		return nil
	})
	return err == nil && empty
}

// storageAnchorDetached reports an anchor that is only a link, or absent, so
// no environment data lives behind it.
func storageAnchorDetached(anchor string) bool {
	if _, err := os.Readlink(anchor); err == nil {
		return true
	}
	_, err := os.Lstat(anchor)
	return errors.Is(err, os.ErrNotExist)
}

func GetStorageLocation(profile string) (StorageLocation, error) {
	lock, err := openStorageLock(profile, false)
	if err != nil {
		return StorageLocation{}, err
	}
	defer lock.Close()
	return getStorageLocation(profile)
}

// AcquireStorageUse holds the same shared lease for the entire Cage command,
// including detached hostagents. A migration cannot run in the launch window.
func AcquireStorageUse(profile string) (*os.File, StorageLocation, error) {
	lock, err := openStorageLock(profile, false)
	if err != nil {
		return nil, StorageLocation{}, err
	}
	loc, err := getStorageLocation(profile)
	if err != nil {
		lock.Close()
		return nil, loc, err
	}
	return lock, loc, nil
}

func openStorageLock(profile string, exclusive bool) (*os.File, error) {
	return openStorageLockWithRuntime(context.Background(), profile, exclusive, nil)
}

func openStorageLockWithRuntime(ctx context.Context, profile string, exclusive bool, runtime StorageRuntime) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(profile, "environment-storage.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	ok, err := lockStorageFile(f, exclusive)
	if err != nil || !ok {
		f.Close()
		if err == nil {
			err = errors.New("环境正在运行或迁移中，请停止环境并等待当前操作完成")
		}
		return nil, err
	}
	if _, err = os.Stat(filepath.Join(profile, pendingFile)); errors.Is(err, os.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	if !exclusive {
		f.Close()
		// Acquire exclusively before attempting recovery, then reacquire a
		// shared lease. Recheck the journal once more under the new lease.
		w, err := openStorageLockWithRuntime(ctx, profile, true, runtime)
		if err != nil {
			return nil, err
		}
		w.Close()
		return openStorageLockWithRuntime(ctx, profile, false, runtime)
	}
	if err = recoverStorageWithRuntime(ctx, profile, runtime); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func ValidateStorageTarget(profile, directory string) error {
	app, err := runningApplicationDir()
	if err != nil {
		return err
	}
	return validateStorageTarget(profile, directory, app, runtime.GOOS)
}

func validateStorageTarget(profile, directory, app, platform string) error {
	if _, err := os.Readlink(storageAnchor(profile)); err == nil {
		r, err := readStorageRecord(profile)
		if err != nil {
			return err
		}
		if r.Directory == "" {
			return errors.New("当前环境使用手动配置的目录链接。请先恢复原目录，再使用 Cage lite 迁移")
		}
	}
	if !filepath.IsAbs(directory) || filepath.Clean(directory) == filepath.VolumeName(directory)+string(os.PathSeparator) {
		return errors.New("请选择本地磁盘上的专用绝对路径，不能使用磁盘根目录")
	}
	target, err := StoragePhysicalPath(directory)
	if err != nil {
		return err
	}
	if platform == "windows" {
		excluded := windowsTargetStorageExcludedRoots()
		if windowsStoragePathExcluded(directory, excluded) || windowsStoragePathExcluded(target, excluded) {
			return errors.New("环境存储不能放在 AppData 或临时目录中，请选择其他本地文件夹")
		}
	}
	// Check the actual mount, including junctions and symlinked parents.
	existing := target
	for {
		if _, err = os.Stat(existing); err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(existing) == existing {
			return err
		}
		existing = filepath.Dir(existing)
	}
	if sameStoragePath(existing, target) {
		root, e := storageMountRoot(existing)
		if e != nil {
			return e
		}
		if root {
			return errors.New("请在磁盘内新建专用文件夹，不能使用卷根目录")
		}
	}
	if err = localStorageVolume(existing); err != nil {
		return err
	}
	private, err := StoragePrivatePaths(profile)
	if err != nil {
		return err
	}
	private = append(private, profile, EnvironmentDir(profile))
	appData := windowsApplicationDataDirectory(app, platform)
	// Windows reserves this one data folder beside its program files. The
	// installer preserves it by file ownership during update and uninstall.
	if appData == "" || !sameStoragePath(directory, appData) {
		private = append(private, app)
	}
	for _, p := range private {
		real, e := StoragePhysicalPath(p)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if StoragePathsOverlap(directory, p) || (real != "" && StoragePathsOverlap(target, real)) {
			return errors.New("请选择独立空目录，不能与程序、配置、工作区、现有存储或备份重叠")
		}
	}
	if info, e := os.Lstat(directory); e == nil && (!info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0) {
		return errors.New("目标必须是本地真实目录")
	} else if e != nil && !errors.Is(e, os.ErrNotExist) {
		return e
	}
	entries, err := os.ReadDir(directory)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		return errors.New("环境存储需要专用空目录，请新建文件夹")
	}
	return nil
}

func stoppedStorage(source string) error {
	// Examine every instance, including interrupted base construction.
	instances, err := os.ReadDir(filepath.Join(source, "lima"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, inst := range instances {
		if !inst.IsDir() || strings.HasPrefix(inst.Name(), "_") {
			continue
		}
		dir := filepath.Join(source, "lima", inst.Name())
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if !strings.HasSuffix(name, ".pid") && name != "cage-running.json" {
				continue
			}
			data, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return err
			}
			var pid int
			started := ""
			if name == "cage-running.json" {
				if len(bytes.TrimSpace(data)) == 0 || !json.Valid(data) {
					// Records are replaced atomically after fsync, so an empty or
					// cut-off file only comes from an interrupted write and names no live VM.
					continue
				}
				var record runningProfile
				err = json.Unmarshal(data, &record)
				pid, started = record.PID, record.Started
			} else {
				pid, err = strconv.Atoi(strings.TrimSpace(string(data)))
			}
			if err != nil || pid < 1 {
				return fmt.Errorf("无法核验虚拟机进程记录 %s", name)
			}
			if profileProcessAlive(pid) && ProcessStartMatches(pid, started) {
				return fmt.Errorf("请先停止虚拟机 %s，再迁移环境", inst.Name())
			}
		}
	}
	return nil
}

func MoveStorage(ctx context.Context, profile, directory string, expected StorageLocation, report func(copied, total int64)) (loc StorageLocation, err error) {
	return MoveStorageWithRuntime(ctx, profile, directory, expected, nil, report)
}

func MoveStorageWithRuntime(ctx context.Context, profile, directory string, expected StorageLocation, runtime StorageRuntime, report func(copied, total int64)) (loc StorageLocation, err error) {
	lock, err := openStorageLockWithRuntime(ctx, profile, true, runtime)
	if err != nil {
		return loc, err
	}
	defer lock.Close()
	if _, bindingErr := os.Stat(filepath.Join(profile, "windows-guest.json")); bindingErr == nil && runtime == nil {
		return loc, errors.New("Windows 客机迁移需要同步更新系统管理助手的磁盘绑定")
	} else if bindingErr != nil && !errors.Is(bindingErr, os.ErrNotExist) {
		return loc, bindingErr
	}
	loc, err = getStorageLocation(profile)
	missing := expected.Missing && loc.Missing && errors.Is(err, ErrStorageMissing)
	if err != nil && !missing {
		return loc, err
	}
	if missing && runtime != nil {
		return loc, err
	}
	if !sameStoragePath(expected.Directory, loc.Directory) || expected.HasEnvironment != loc.HasEnvironment || expected.Missing != loc.Missing {
		return loc, errors.New("环境或存储位置已改变，请重新选择")
	}
	if err = ValidateStorageTarget(profile, directory); err != nil {
		return loc, err
	}
	directory, err = StoragePhysicalPath(directory)
	if err != nil {
		return loc, err
	}
	anchor := storageAnchor(profile)
	if !missing {
		if err = stoppedStorage(anchor); err != nil {
			return loc, err
		}
	}
	previous, err := readStorageRecord(profile)
	if err != nil {
		return loc, err
	}
	var token [16]byte
	if _, err = rand.Read(token[:]); err != nil {
		return loc, err
	}
	id := fmt.Sprintf("%x", token)
	next := storageRecord{Directory: directory, ID: id, Backups: append([]string(nil), previous.Backups...)}
	anchorBackup := filepath.Join(profile, "state-backup-"+id)
	src := anchor
	info, statErr := os.Lstat(anchor)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return loc, statErr
	}
	// A deleted directory has nothing to copy or keep; its dangling link is
	// still renamed aside so an interrupted switch can be rolled back.
	if statErr == nil && !missing {
		backup := anchorBackup
		if loc.Custom {
			backup = loc.Directory
			src = filepath.Join(loc.Directory, "state")
		}
		next.Backups = append(next.Backups, backup)
	}
	move := storageMove{Next: next, PreviousCustom: loc.Custom}
	var excluded []string
	if runtime != nil {
		snapshot, snapshotErr := runtime.Snapshot(ctx, src)
		if snapshotErr != nil {
			return loc, snapshotErr
		}
		backup := anchorBackup
		if loc.Custom {
			backup = src
		}
		move.Runtime = runtime.Name()
		move.Transition = StorageTransition{ID: id, Source: src, Destination: filepath.Join(directory, "state"), Backup: backup, State: snapshot.State}
		if move.Runtime == "" || !json.Valid(snapshot.State) {
			return loc, errors.New("客机存储事务缺少有效的恢复信息")
		}
		for _, retained := range snapshot.Backups {
			if !filepath.IsAbs(retained) || StoragePathsOverlap(retained, directory) {
				return loc, errors.New("客机备份路径与迁移目标冲突")
			}
			move.Next.Backups = append(move.Next.Backups, retained)
		}
		next = move.Next
		for _, path := range snapshot.Excluded {
			if !filepath.IsAbs(path) || sameStoragePath(path, src) || !StorageContains(src, path) {
				return loc, errors.New("客机管理文件超出当前存储目录")
			}
		}
		excluded = snapshot.Excluded
	}
	if err = host.EnsurePrivateDir(directory); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return loc, fmt.Errorf("无法将目标目录设为仅当前用户可访问。请选择自己新建且可以修改权限的空文件夹：%w", err)
		}
		return loc, err
	}
	if err = ValidateStorageTarget(profile, directory); err != nil {
		return loc, err
	}
	if err = writeStorageJSON(filepath.Join(profile, pendingFile), move); err != nil {
		return loc, err
	}
	// Recovery only removes files under the newly claimed target with a
	// matching random identity. It never recursively removes an old copy.
	defer func() {
		// A cancelled copy still needs bounded time to restore its VM binding.
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Minute)
		defer cancel()
		if recErr := recoverStorageWithRuntime(recovery, profile, runtime); recErr != nil {
			err = errors.Join(err, fmt.Errorf("恢复迁移：%w", recErr))
		}
	}()
	if err = claimStorageTarget(directory, id); err != nil {
		return loc, err
	}
	destState := filepath.Join(directory, "state")
	if err = os.Mkdir(destState, 0700); err != nil {
		return loc, err
	}
	// An independently created state directory must never be mistaken for
	// one owned by this transfer when recovering after a failed mkdir.
	if err = claimStorageTarget(destState, id); err != nil {
		_ = os.Remove(destState)
		return loc, err
	}
	if runtime != nil {
		if err = runtime.Begin(ctx, move.Transition); err != nil {
			return loc, err
		}
	}
	if info != nil && !missing {
		if err = copyStorageExcluding(ctx, src, destState, excluded, report); err != nil {
			return loc, err
		}
	}
	staged := filepath.Join(profile, ".storage-link-"+id)
	if err = linkStorage(staged, destState); err != nil {
		return loc, err
	}
	if err = syncStorageDir(directory); err != nil {
		return loc, err
	}
	if err = ctx.Err(); err != nil {
		return loc, err
	}
	if runtime != nil {
		if err = runtime.Switch(ctx, move.Transition); err != nil {
			return loc, err
		}
	}
	if err = ctx.Err(); err != nil {
		return loc, err
	}
	if info != nil {
		if err = renameStorage(anchor, anchorBackup); err != nil {
			return loc, err
		}
	}
	if err = renameStorage(staged, anchor); err != nil {
		return loc, err
	}
	if err = writeStorageJSON(filepath.Join(profile, locationFile), next); err != nil {
		return loc, err
	}
	return getStorageLocation(profile)
}

func claimStorageTarget(dir, id string) error {
	f, err := os.OpenFile(filepath.Join(dir, storageMarker), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, id)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

const resetPrefix = "state-reset-"

// ResetStorage sets aside a storage Cage can neither use nor recover: the
// state anchor (a directory, or a link to a custom location), the location
// record, an unfinished move's journal, staging link and backups. They are
// moved, never deleted, into one new folder in the profile, which is
// returned; a custom location's own files stay where they are. The
// environment then uses the default location and is prepared again (#846).
// The exclusive lock is taken without replaying the journal, which is what
// cannot complete.
func ResetStorage(profile string) (string, error) {
	f, err := os.OpenFile(filepath.Join(profile, "environment-storage.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if ok, err := lockStorageFile(f, true); err != nil || !ok {
		if err == nil {
			err = errors.New("环境正在运行或迁移中，请停止环境并等待当前操作完成")
		}
		return "", err
	}
	// Names sort by time, so the location reports the latest one.
	stamp := time.Now().Format("20060102-150405")
	archive := filepath.Join(profile, resetPrefix+stamp)
	for n := 2; ; n++ {
		if err = os.Mkdir(archive, 0700); !errors.Is(err, os.ErrExist) {
			break
		}
		archive = filepath.Join(profile, fmt.Sprintf("%s%s-%d", resetPrefix, stamp, n))
	}
	if err != nil {
		return "", err
	}
	entries, err := os.ReadDir(profile)
	if err != nil {
		return archive, err
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == "state" || name == locationFile || name == pendingFile ||
			strings.HasPrefix(name, "state-backup-") || strings.HasPrefix(name, ".storage-link-") {
			if err = renameStorage(filepath.Join(profile, name), filepath.Join(archive, name)); err != nil {
				return archive, fmt.Errorf("无法移走 %s：%w", name, err)
			}
		}
	}
	return archive, syncStorageDir(profile)
}

func recoverStorage(profile string) error {
	return recoverStorageWithRuntime(context.Background(), profile, nil)
}

func recoverStorageWithRuntime(ctx context.Context, profile string, runtime StorageRuntime) error {
	journal := filepath.Join(profile, pendingFile)
	b, err := os.ReadFile(journal)
	if err != nil {
		return err
	}
	var p storageMove
	if err = json.Unmarshal(b, &p); err != nil {
		return err
	}
	next := p.Next
	if !validStorageID(next.ID) || !filepath.IsAbs(next.Directory) {
		return errors.New("存储迁移记录损坏")
	}
	if p.Runtime != "" && (runtime == nil || runtime.Name() != p.Runtime) {
		return ErrStorageRuntimeRecovery
	}
	if p.Runtime != "" && (p.Transition.ID != next.ID || !sameStoragePath(p.Transition.Destination, filepath.Join(next.Directory, "state")) || !filepath.IsAbs(p.Transition.Source) || !filepath.IsAbs(p.Transition.Backup) || !json.Valid(p.Transition.State)) {
		return errors.New("客机存储恢复记录损坏")
	}
	r, err := readStorageRecord(profile)
	if err != nil {
		return err
	}
	old := filepath.Join(profile, "state-backup-"+next.ID)
	stage := filepath.Join(profile, ".storage-link-"+next.ID)
	anchor := storageAnchor(profile)
	dest := filepath.Join(next.Directory, "state")
	if r.ID == next.ID {
		if p.Runtime != "" {
			if err = runtime.Recover(ctx, p.Transition, true); err != nil {
				return err
			}
		}
		if token, e := os.ReadFile(filepath.Join(dest, storageMarker)); e == nil && string(token) == next.ID {
			if err = os.Remove(filepath.Join(dest, storageMarker)); err != nil {
				return err
			}
		}
		if p.PreviousCustom {
			if err = os.Remove(old); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	} else {
		if t, e := os.Readlink(anchor); e == nil && sameStoragePath(t, dest) {
			if err = os.Remove(anchor); err != nil {
				return err
			}
		}
		if _, e := os.Lstat(old); e == nil {
			if _, e = os.Lstat(anchor); !errors.Is(e, os.ErrNotExist) {
				return fmt.Errorf("请保留旧环境并检查迁移目录：%s", old)
			}
			if err = renameStorage(old, anchor); err != nil {
				return err
			}
		} else if !errors.Is(e, os.ErrNotExist) {
			return e
		}
		if p.Runtime != "" {
			if err = runtime.Recover(ctx, p.Transition, false); err != nil {
				return err
			}
		}
		// Disconnected destination disks never prevent resuming the old copy.
		marker := filepath.Join(next.Directory, storageMarker)
		if token, e := os.ReadFile(marker); e == nil && string(token) == next.ID {
			if owner, e := os.ReadFile(filepath.Join(dest, storageMarker)); e == nil && string(owner) == next.ID {
				if err = os.RemoveAll(dest); err != nil {
					return err
				}
			}
			if err = os.Remove(marker); err != nil {
				return err
			}
		}
	}
	if err = os.Remove(stage); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return os.Remove(journal)
}
