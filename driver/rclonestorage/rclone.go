package rclonestorage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	stdfs "io/fs"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configfile"
	"github.com/rclone/rclone/fs/hash"
	"github.com/rclone/rclone/fs/object"
	"github.com/rclone/rclone/fs/operations"
	"github.com/rclone/rclone/fs/walk"

	// Backends (all)
	_ "github.com/rclone/rclone/backend/all"

	"github.com/goforj/storage/storagecore"
)

// init registers package integration before callers construct storage.
func init() {
	storagecore.RegisterDriver("rclone", func(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
		return newFromDiskConfig(ctx, cfg)
	})
}

type driver struct {
	fs        fs.Fs
	prefix    string
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

// Config defines an rclone-backed storage disk.
//
// All disks in a process share one rclone configuration. Define the remotes together and select each by name. Rclone 1.76 blocks HTTPS-to-HTTP redirects by default.
//
// Use trusted remotes. A local Rclone remote uses the filesystem's symlink behavior. Use the standalone local storage driver for operations confined to a filesystem root.
// @group GoDoc
type Config struct {
	Remote           string
	Prefix           string
	RcloneConfigPath string
	RcloneConfigData string
}

// DriverName returns the registry identifier for rclone-backed storage.
func (Config) DriverName() string { return "rclone" }

// ResolvedConfig maps rclone remote and configuration settings into storagecore.
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver:           "rclone",
		Remote:           c.Remote,
		Prefix:           c.Prefix,
		RcloneConfigPath: c.RcloneConfigPath,
		RcloneConfigData: c.RcloneConfigData,
	}
}

var (
	rcloneConfigMu     sync.Mutex
	rcloneConfigured   bool
	initErr            error
	initConfigKind     string
	initConfigPath     string
	initConfigDataHash [sha256.Size]byte
	setConfigPath      = config.SetConfigPath
	installConfig      = configfile.Install
	newRcloneFS        = fs.NewFs
)

// New opens an Rclone remote. All disks in a process share one Rclone configuration. Define the backups remote before opening this disk.
// @group Driver Constructors
//
// Example: rclone storage
//
//	disk, err := rclonestorage.New(context.Background(), rclonestorage.Config{
//		Remote: "backups:archive",
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.Close()
func New(ctx context.Context, cfg Config) (storagecore.Storage, error) {
	return newFromDiskConfig(ctx, cfg.ResolvedConfig())
}

// newFromDiskConfig serializes process-global rclone initialization before creating the remote filesystem.
func newFromDiskConfig(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.Remote == "" {
		return nil, fmt.Errorf("storage: rclone storage requires remote")
	}

	prefix, err := storagecore.NormalizePath(cfg.Prefix)
	if err != nil {
		return nil, err
	}

	rcloneConfigMu.Lock()
	defer rcloneConfigMu.Unlock()
	if err := initRcloneLocked(cfg); err != nil {
		return nil, err
	}

	rcloneFS, err := newRcloneFS(ctx, cfg.Remote)
	if err != nil {
		return nil, fmt.Errorf("storage: create rclone fs: %w", err)
	}

	return &driver{
		fs:     rcloneFS,
		prefix: prefix,
	}, nil
}

// Get reads one rclone object and preserves both transfer and close failures.
func (d *driver) Get(ctx context.Context, p string) ([]byte, error) {
	ctx = normalizeContext(ctx)
	rc, err := d.ReadStream(ctx, p)
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	readErr := copyContext(ctx, &data, rc)
	closeErr := rc.Close()
	if readErr != nil {
		return nil, joinCleanup(wrapError(readErr), wrapError(closeErr))
	}
	if closeErr != nil {
		return nil, wrapError(closeErr)
	}
	return data.Bytes(), nil
}

// ReadStream opens the file through the configured remote.
func (d *driver) ReadStream(ctx context.Context, p string) (io.ReadCloser, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return nil, err
	}
	if d.stripPrefix(remote) == "" {
		return nil, fmt.Errorf("%w: logical root cannot be read as an object", storagecore.ErrForbidden)
	}
	obj, err := d.fs.NewObject(ctx, remote)
	if err != nil {
		return nil, wrapError(err)
	}
	reader, err := obj.Open(ctx)
	return reader, wrapError(err)
}

// Put creates the destination parent and uploads an object with current modification time.
func (d *driver) Put(ctx context.Context, p string, contents []byte) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(remote) == "" {
		return fmt.Errorf("%w: logical root cannot be used as an object", storagecore.ErrForbidden)
	}
	if err := d.makeObjectParent(ctx, remote); err != nil {
		return err
	}

	modTime := time.Now().UTC()
	src := object.NewStaticObjectInfo(remote, modTime, int64(len(contents)), true, nil, nil)
	if _, err := d.fs.Put(ctx, bytes.NewReader(contents), src); err != nil {
		return wrapError(err)
	}
	return nil
}

// makeObjectParent prepares the destination on remotes that require existing parent directories.
func (d *driver) makeObjectParent(ctx context.Context, remote string) error {
	if dir := path.Dir(remote); dir != "." {
		return wrapError(d.fs.Mkdir(ctx, dir))
	}
	return nil
}

// MakeDir delegates recursive directory creation and treats the logical root as existing.
func (d *driver) MakeDir(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(remote) == "" {
		return nil
	}
	if err := d.fs.Mkdir(ctx, remote); err != nil {
		return wrapError(err)
	}
	return nil
}

// Delete stats the path before selecting rclone object or empty-directory removal.
func (d *driver) Delete(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(remote) == "" {
		return fmt.Errorf("%w: cannot delete storage root", storagecore.ErrForbidden)
	}
	entry, err := d.Stat(ctx, p)
	if err != nil {
		return err
	}
	if entry.IsDir {
		if err := d.fs.Rmdir(ctx, remote); err != nil {
			return wrapError(err)
		}
		return nil
	}
	obj, err := d.fs.NewObject(ctx, remote)
	if err != nil {
		return wrapError(err)
	}
	if err := obj.Remove(ctx); err != nil {
		return wrapError(err)
	}
	return nil
}

// Stat reconciles object lookup, directory listing, and parent entries across rclone backends.
func (d *driver) Stat(ctx context.Context, p string) (storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return storagecore.Entry{}, err
	}
	if err := ctx.Err(); err != nil {
		return storagecore.Entry{}, err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return storagecore.Entry{}, err
	}
	if d.stripPrefix(remote) == "" {
		return storagecore.Entry{Path: "", IsDir: true}, nil
	}
	obj, err := d.fs.NewObject(ctx, remote)
	if err == nil {
		return storagecore.Entry{Path: d.stripPrefix(remote), Size: obj.Size(), IsDir: false}, nil
	}
	if errors.Is(err, fs.ErrorIsDir) {
		return storagecore.Entry{Path: d.stripPrefix(remote), IsDir: true}, nil
	}
	if !isNotFound(err) {
		return storagecore.Entry{}, wrapError(err)
	}
	if _, listErr := d.fs.List(ctx, remote); listErr == nil {
		return storagecore.Entry{Path: d.stripPrefix(remote), IsDir: true}, nil
	} else if !isNotFound(listErr) {
		return storagecore.Entry{}, wrapError(listErr)
	}

	parent := path.Dir(remote)
	if parent == "." {
		parent = ""
	}
	entries, listErr := d.fs.List(ctx, parent)
	if listErr != nil {
		return storagecore.Entry{}, wrapError(listErr)
	}
	for _, entry := range entries {
		if entry.Remote() != remote {
			continue
		}
		if _, ok := entry.(fs.Directory); ok {
			return storagecore.Entry{Path: d.stripPrefix(remote), IsDir: true}, nil
		}
		return storagecore.Entry{Path: d.stripPrefix(remote), Size: entry.Size(), IsDir: false}, nil
	}
	return storagecore.Entry{}, fmt.Errorf("%w: object not found", storagecore.ErrNotFound)
}

// Exists probes concrete objects without reporting directories as files.
func (d *driver) Exists(ctx context.Context, p string) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return false, err
	}
	if d.stripPrefix(remote) == "" {
		return false, nil
	}
	_, err = d.fs.NewObject(ctx, remote)
	if err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, wrapError(err)
	}
	return true, nil
}

// List converts rclone entries to sorted logical paths and zeroes directory sizes.
func (d *driver) List(ctx context.Context, p string) ([]storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return nil, err
	}
	entries, err := d.fs.List(ctx, remote)
	if err != nil {
		if d.stripPrefix(remote) == "" && isNotFound(err) {
			return []storagecore.Entry{}, nil
		}
		return nil, wrapError(err)
	}

	var result []storagecore.Entry
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rel := d.stripPrefix(entry.Remote())
		if rel == "" {
			continue
		}

		if err := storagecore.ValidateEntryPath(rel); err != nil {
			return nil, err
		}
		isDir := false
		size := entry.Size()
		if _, ok := entry.(fs.Directory); ok {
			isDir = true
			size = 0
		}

		result = append(result, storagecore.Entry{
			Path:  rel,
			Size:  size,
			IsDir: isDir,
		})
	}
	slices.SortFunc(result, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return result, nil
}

// ListPage paginates the deterministic snapshot returned by ListContext.
func (d *driver) ListPage(ctx context.Context, p string, offset, limit int) (storagecore.ListPageResult, error) {
	entries, err := d.List(ctx, p)
	if err != nil {
		return storagecore.ListPageResult{}, err
	}
	return storagecore.PaginateEntries(entries, offset, limit), nil
}

// Walk snapshots recursive rclone entries before invoking sorted user callbacks.
func (d *driver) Walk(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if fn == nil {
		return fmt.Errorf("%w: walk callback is required", storagecore.ErrForbidden)
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return err
	}
	rootEntry, err := d.Stat(ctx, p)
	if err != nil {
		return err
	}
	if !rootEntry.IsDir {
		return fn(rootEntry)
	}
	var result []storagecore.Entry
	err = walk.ListR(ctx, d.fs, remote, true, -1, walk.ListAll, func(entries fs.DirEntries) error {
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			rel := d.stripPrefix(entry.Remote())
			if rel == "" || rel == d.stripPrefix(remote) {
				continue
			}
			if err := storagecore.ValidateEntryPath(rel); err != nil {
				return err
			}
			isDir := false
			size := entry.Size()
			if _, ok := entry.(fs.Directory); ok {
				isDir = true
				size = 0
			}
			result = append(result, storagecore.Entry{Path: rel, Size: size, IsDir: isDir})
		}
		return nil
	})
	if err != nil {
		if d.stripPrefix(remote) == "" && isNotFound(err) {
			return nil
		}
		return wrapError(err)
	}
	slices.SortFunc(result, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	for _, entry := range result {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(entry); err != nil {
			return err
		}
	}
	return nil
}

// Copy uses Rclone's transfer engine to copy without loading the whole object into memory.
func (d *driver) Copy(ctx context.Context, src, dst string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	srcPath, err := storagecore.NormalizePath(src)
	if err != nil {
		return err
	}
	dstPath, err := storagecore.NormalizePath(dst)
	if err != nil {
		return err
	}
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("%w: logical root cannot be used as an object", storagecore.ErrForbidden)
	}
	source, err := d.fs.NewObject(ctx, storagecore.JoinPrefix(d.prefix, srcPath))
	if err != nil {
		return wrapError(err)
	}
	if srcPath == dstPath {
		return nil
	}
	return d.copyObject(ctx, source, storagecore.JoinPrefix(d.prefix, dstPath))
}

// copyObject allows Rclone to use a provider copy or stage a streamed upload as the remote supports.
func (d *driver) copyObject(ctx context.Context, source fs.Object, destination string) error {
	if err := d.makeObjectParent(ctx, destination); err != nil {
		return err
	}

	// Move relies on an actual copy before deleting the source, even when the host
	// app uses Rclone's CLI settings for its own transfers.
	ctx, config := fs.AddConfig(ctx)
	config.DryRun = false
	config.Interactive = false
	config.NameTransform = nil
	config.Inplace = false
	config.LowLevelRetries = max(config.LowLevelRetries, 1)
	_, err := operations.Copy(ctx, d.fs, nil, destination, source)
	return wrapError(err)
}

// Move uses native local file renames or verifies a copy before deleting the source.
func (d *driver) Move(ctx context.Context, src, dst string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	srcPath, err := storagecore.NormalizePath(src)
	if err != nil {
		return err
	}
	dstPath, err := storagecore.NormalizePath(dst)
	if err != nil {
		return err
	}
	if srcPath == "" || dstPath == "" {
		return fmt.Errorf("%w: logical root cannot be moved", storagecore.ErrForbidden)
	}
	srcEntry, err := d.Stat(ctx, src)
	if err != nil {
		return err
	}
	if srcPath == dstPath {
		return nil
	}
	features := d.fs.Features()
	caseInsensitive := features != nil && features.CaseInsensitive
	local := features != nil && features.IsLocal
	if caseInsensitive && strings.EqualFold(srcPath, dstPath) {
		return fmt.Errorf("%w: source and destination may refer to the same object", storagecore.ErrConflict)
	}
	move := rcloneMoveTree{d}
	if srcEntry.IsDir {
		return storagecore.MoveDir(ctx, move, src, dst)
	}
	srcKey := storagecore.JoinPrefix(d.prefix, srcPath)
	dstKey := storagecore.JoinPrefix(d.prefix, dstPath)
	if local && features.Move != nil {
		source, err := d.fs.NewObject(ctx, srcKey)
		if err != nil {
			return wrapError(err)
		}
		// A native rename handles filesystem aliases that string comparison
		// cannot detect, such as equivalent paths through symlinked parents.
		if _, err := features.Move(ctx, source, dstKey); !errors.Is(err, fs.ErrorCantMove) {
			return wrapError(err)
		}
	}
	if err := d.checkMoveDestination(ctx, srcKey, dstKey, caseInsensitive, local); err != nil {
		return err
	}
	revision, err := move.CopyMoveFile(ctx, srcPath, dstPath)
	if err != nil {
		return err
	}
	return move.DeleteMoveFile(ctx, srcPath, revision)
}

// checkMoveDestination prevents copy-then-delete from overwriting a possible alias.
func (d *driver) checkMoveDestination(ctx context.Context, src, dst string, caseInsensitive, local bool) error {
	if !local {
		srcName := operations.ToNormal(src, true, false)
		dstName := operations.ToNormal(dst, true, false)
		if srcName != dstName && !(caseInsensitive && strings.EqualFold(srcName, dstName)) {
			return nil
		}
	}

	// A filesystem can alias paths through mounts or symlinks. If native
	// rename is unavailable, only copy a local file to an unused name.
	if _, err := d.fs.NewObject(ctx, dst); err != nil {
		if isNotFound(err) {
			return nil
		}
		return wrapError(err)
	}
	if local {
		return fmt.Errorf("%w: native rename unavailable and destination already exists", storagecore.ErrConflict)
	}
	return fmt.Errorf("%w: source and destination may refer to the same object", storagecore.ErrConflict)
}

// rcloneMoveTree lets file and directory moves verify content without buffering entire files.
type rcloneMoveTree struct {
	*driver
}

// CopyMoveFile verifies that the destination contains the observed source bytes.
// Move and storagecore.MoveDir supply normalized paths.
func (d rcloneMoveTree) CopyMoveFile(ctx context.Context, src, dst string) (string, error) {
	source, err := d.fs.NewObject(ctx, storagecore.JoinPrefix(d.prefix, src))
	if err != nil {
		return "", wrapError(err)
	}
	revision, err := moveChecksum(ctx, source)
	if err != nil {
		return "", fmt.Errorf("storage: read move source %q: %w", src, err)
	}
	destinationPath := storagecore.JoinPrefix(d.prefix, dst)
	if err := d.copyObject(ctx, source, destinationPath); err != nil {
		return "", err
	}
	destination, err := d.fs.NewObject(ctx, destinationPath)
	if err != nil {
		return "", wrapError(err)
	}
	copied, err := moveChecksum(ctx, destination)
	if err != nil {
		return "", fmt.Errorf("storage: verify move destination %q: %w", dst, err)
	}
	if copied != revision {
		return "", fmt.Errorf("%w: copy of %q differs from the observed source", storagecore.ErrConflict, src)
	}
	return revision, nil
}

// DeleteMoveFile preserves an observed rewrite. Callers must reserve the source through removal.
func (d rcloneMoveTree) DeleteMoveFile(ctx context.Context, src, revision string) error {
	source, err := d.fs.NewObject(ctx, storagecore.JoinPrefix(d.prefix, src))
	if err != nil {
		return wrapError(err)
	}
	current, err := moveChecksum(ctx, source)
	if err != nil {
		return fmt.Errorf("storage: verify move source %q: %w", src, err)
	}
	if current != revision {
		return fmt.Errorf("%w: source %q changed after copy", storagecore.ErrConflict, src)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return wrapError(source.Remove(ctx))
}

// DeleteMoveDirectory only removes directories, even if a file takes the path after Stat.
func (d rcloneMoveTree) DeleteMoveDirectory(ctx context.Context, name string) error {
	entry, err := d.Stat(ctx, name)
	if err != nil {
		return err
	}
	if !entry.IsDir {
		return fmt.Errorf("%w: moved directory %q was replaced by a file", storagecore.ErrConflict, name)
	}
	return wrapError(d.fs.Rmdir(ctx, storagecore.JoinPrefix(d.prefix, entry.Path)))
}

// moveChecksum hashes an object with bounded memory and preserves read and close failures.
func moveChecksum(ctx context.Context, obj fs.Object) (string, error) {
	reader, err := obj.Open(ctx)
	if err != nil {
		return "", wrapError(err)
	}
	digest := sha256.New()
	readErr := copyContext(ctx, digest, reader)
	if err := joinCleanup(wrapError(readErr), wrapError(reader.Close())); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), nil
}

// URL uses the backend's PublicLink feature and preserves unsupported distinctions.
func (d *driver) URL(ctx context.Context, p string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return "", err
	}
	if d.stripPrefix(remote) == "" {
		return "", fmt.Errorf("%w: logical root does not have an object URL", storagecore.ErrForbidden)
	}
	features := d.fs.Features()
	if features == nil || features.PublicLink == nil {
		return "", storagecore.ErrUnsupported
	}
	url, err := operations.PublicLink(ctx, d.fs, remote, 0, false)
	if err != nil {
		if isNotFound(err) || errors.Is(err, fs.ErrorPermissionDenied) {
			return "", wrapError(err)
		}
		if errors.Is(err, fs.ErrorCantShareDirectories) || errors.Is(err, fs.ErrorNotImplemented) {
			return "", fmt.Errorf("%w: %w", storagecore.ErrUnsupported, err)
		}
		return "", err
	}
	return url, nil
}

// ModTime returns the object's mod time. Intended for testing only.
func (d *driver) ModTime(ctx context.Context, p string) (time.Time, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return time.Time{}, err
	}
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	remote, err := d.fullPath(p)
	if err != nil {
		return time.Time{}, err
	}
	if d.stripPrefix(remote) == "" {
		return time.Time{}, fmt.Errorf("%w: logical root has no object modification time", storagecore.ErrForbidden)
	}
	obj, err := d.fs.NewObject(ctx, remote)
	if err != nil {
		return time.Time{}, wrapError(err)
	}
	return obj.ModTime(ctx).UTC(), nil
}

// initRclone serializes process-global rclone configuration changes.
func initRclone(cfg storagecore.ResolvedConfig) error {
	rcloneConfigMu.Lock()
	defer rcloneConfigMu.Unlock()
	return initRcloneLocked(cfg)
}

// initRcloneLocked installs one immutable process-wide config identity and rejects later conflicts.
func initRcloneLocked(cfg storagecore.ResolvedConfig) error {
	if initErr != nil {
		return initErr
	}
	if cfg.RcloneConfigData != "" && cfg.RcloneConfigPath != "" {
		return fmt.Errorf("storage: only one of RcloneConfigPath or RcloneConfigData may be set")
	}

	kind := "default"
	identity := config.GetConfigPath()
	dataHash := [sha256.Size]byte{}
	if cfg.RcloneConfigData != "" {
		kind = "inline"
		dataHash = sha256.Sum256([]byte(cfg.RcloneConfigData))
		identity = fmt.Sprintf("%x", dataHash)
	} else if cfg.RcloneConfigPath != "" {
		kind = "path"
		identity = cfg.RcloneConfigPath
	}

	if rcloneConfigured {
		if initErr != nil {
			return initErr
		}
		same := kind == initConfigKind
		if same && kind == "default" {
			same = identity == initConfigPath
		}
		if same && kind == "path" {
			same = identity == initConfigPath
		}
		if same && kind == "inline" {
			same = dataHash == initConfigDataHash
		}
		if !same {
			return fmt.Errorf("storage: rclone is already initialized with a different process-global config")
		}
		return nil
	}

	if kind == "inline" {
		storage, err := newMemoryStorage(cfg.RcloneConfigData)
		if err != nil {
			return err
		}
		rcloneConfigured = true
		initConfigKind = kind
		initConfigPath = "inline-rclone.conf"
		initConfigDataHash = dataHash
		if err := setConfigPath(initConfigPath); err != nil {
			initErr = err
			return initErr
		}
		config.SetData(storage)
		return nil
	}
	rcloneConfigured = true
	initConfigKind = kind
	if kind == "path" {
		initConfigPath = identity
		if err := setConfigPath(initConfigPath); err != nil {
			initErr = err
			return initErr
		}
		installConfig()
		return nil
	}
	initConfigPath = identity
	return nil
}

// Close releases backend-owned connections and workers once using a bounded cleanup context.
func (d *driver) Close() error {
	d.closeOnce.Do(func() {
		d.closed.Store(true)
		features := d.fs.Features()
		if features == nil || features.Shutdown == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		d.closeErr = features.Shutdown(ctx)
	})
	return d.closeErr
}

// closedError prevents work from starting after this driver's backend has been released.
func (d *driver) closedError() error {
	if d.closed.Load() {
		return fmt.Errorf("storage: rclone: %w", stdfs.ErrClosed)
	}
	return nil
}

// fullPath normalizes a logical path before joining the configured rclone prefix.
func (d *driver) fullPath(p string) (string, error) {
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return "", err
	}
	return storagecore.JoinPrefix(d.prefix, normalized), nil
}

// stripPrefix removes only an exact configured component from a remote path.
func (d *driver) stripPrefix(remote string) string {
	if d.prefix == "" {
		return remote
	}
	if remote == d.prefix {
		return ""
	}
	return strings.TrimPrefix(remote, d.prefix+"/")
}

// wrapError maps rclone sentinel failures to portable storage error identities.
func wrapError(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case isNotFound(err):
		return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
	case errors.Is(err, fs.ErrorPermissionDenied):
		return fmt.Errorf("%w: %w", storagecore.ErrForbidden, err)
	case errors.Is(err, fs.ErrorDirectoryNotEmpty) || errors.Is(err, syscall.ENOTEMPTY) || strings.Contains(strings.ToLower(err.Error()), "directory not empty"):
		return fmt.Errorf("%w: %w", storagecore.ErrForbidden, err)
	case errors.Is(err, hash.ErrUnsupported):
		return fmt.Errorf("%w: %w", storagecore.ErrUnsupported, err)
	}
	return err
}

// copyContext transfers bytes while checking cancellation between read cycles.
func copyContext(ctx context.Context, dst io.Writer, src io.Reader) error {
	buffer := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		read, readErr := src.Read(buffer)
		if read > 0 {
			written, writeErr := dst.Write(buffer[:read])
			if writeErr != nil {
				return writeErr
			}
			if written != read {
				return io.ErrShortWrite
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// joinCleanup preserves a primary transfer failure while retaining cleanup errors.
func joinCleanup(primary, cleanup error) error {
	if cleanup == nil {
		return primary
	}
	if primary == nil {
		return cleanup
	}
	return errors.Join(primary, cleanup)
}

// isNotFound recognizes rclone's object, directory, and not-a-file absence sentinels.
func isNotFound(err error) bool {
	return errors.Is(err, fs.ErrorObjectNotFound) ||
		errors.Is(err, fs.ErrorDirNotFound) ||
		errors.Is(err, fs.ErrorNotAFile)
}
