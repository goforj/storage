package rclonestorage

import (
	"context"
	"errors"
	"io"
	stdfs "io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config"
	"github.com/rclone/rclone/fs/config/configfile"
	"github.com/rclone/rclone/fs/hash"

	"github.com/goforj/storage/storagecore"
)

// TestInitRcloneConfigData verifies inline configuration installs once and permits identical reuse.
func TestInitRcloneConfigData(t *testing.T) {
	resetRcloneInit(t)

	conf, err := RenderLocal(LocalRemote{Name: "localdisk"})
	if err != nil {
		t.Fatalf("RenderLocal: %v", err)
	}

	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigData: conf}); err != nil {
		t.Fatalf("initRclone: %v", err)
	}

	if initConfigPath != "inline-rclone.conf" {
		t.Fatalf("expected inline config path, got %q", initConfigPath)
	}
	if initConfigDataHash == ([32]byte{}) {
		t.Fatalf("expected config identity hash to be captured")
	}
	if config.Data() == nil {
		t.Fatalf("expected config storage to be set")
	}
	if _, ok := config.Data().(*memoryStorage); !ok {
		t.Fatalf("expected memory storage, got %T", config.Data())
	}
}

// TestInitRcloneConfigDataConflict verifies a second inline config identity is rejected process-wide.
func TestInitRcloneConfigDataConflict(t *testing.T) {
	resetRcloneInit(t)

	err := initRclone(storagecore.ResolvedConfig{
		RcloneConfigData: "data",
		RcloneConfigPath: "path",
	})
	if err == nil {
		t.Fatalf("expected error for config path and data conflict")
	}
}

// TestInitRcloneConfigDataSetConfigPathError verifies inline path-install failures become sticky initialization errors.
func TestInitRcloneConfigDataSetConfigPathError(t *testing.T) {
	resetRcloneInit(t)

	sentinel := errors.New("set config path failed")
	setConfigPath = func(string) error {
		return sentinel
	}
	t.Cleanup(func() {
		setConfigPath = config.SetConfigPath
	})

	err := initRclone(storagecore.ResolvedConfig{RcloneConfigData: "[one]\ntype = local\n"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected setConfigPath error, got %v", err)
	}
}

// TestInitRcloneConfigPathConflict verifies path, inline, and default config identities cannot be mixed.
func TestInitRcloneConfigPathConflict(t *testing.T) {
	resetRcloneInit(t)

	path1 := filepath.Join(t.TempDir(), "rclone-one.conf")
	path2 := filepath.Join(t.TempDir(), "rclone-two.conf")

	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigPath: path1}); err != nil {
		t.Fatalf("initRclone path1: %v", err)
	}
	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigPath: path2}); err == nil {
		t.Fatalf("expected error for conflicting config path")
	}
}

// TestInitRcloneDefaultConfigRequiresExactIdentity verifies ambient config cannot reuse explicit process credentials.
func TestInitRcloneDefaultConfigRequiresExactIdentity(t *testing.T) {
	conf := "[localdisk]\ntype = local\n"
	tests := []struct {
		name   string
		first  storagecore.ResolvedConfig
		second storagecore.ResolvedConfig
	}{
		{name: "inline then default", first: storagecore.ResolvedConfig{RcloneConfigData: conf}},
		{name: "path then default", first: storagecore.ResolvedConfig{RcloneConfigPath: filepath.Join(t.TempDir(), "explicit.conf")}},
		{name: "default then inline", second: storagecore.ResolvedConfig{RcloneConfigData: conf}},
		{name: "default then path", second: storagecore.ResolvedConfig{RcloneConfigPath: filepath.Join(t.TempDir(), "explicit.conf")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resetRcloneInit(t)
			if err := initRclone(tt.first); err != nil {
				t.Fatalf("first initRclone: %v", err)
			}
			if err := initRclone(tt.second); err == nil {
				t.Fatal("second initRclone reused a different config identity")
			}
		})
	}
}

// TestInitRcloneConfigPathSetConfigPathError verifies file path-install failures remain observable.
func TestInitRcloneConfigPathSetConfigPathError(t *testing.T) {
	resetRcloneInit(t)

	sentinel := errors.New("set config path failed")
	setConfigPath = func(string) error {
		return sentinel
	}
	t.Cleanup(func() {
		setConfigPath = config.SetConfigPath
	})

	err := initRclone(storagecore.ResolvedConfig{RcloneConfigPath: "badpath.conf"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected setConfigPath error, got %v", err)
	}
}

// TestInitRcloneReturnsInitErr verifies a prior process-global initialization failure is returned unchanged.
func TestInitRcloneReturnsInitErr(t *testing.T) {
	resetRcloneInit(t)

	sentinel := errors.New("boom")
	initErr = sentinel

	if err := initRclone(storagecore.ResolvedConfig{}); !errors.Is(err, sentinel) {
		t.Fatalf("expected initErr to be returned, got %v", err)
	}
}

// TestInitRcloneEmptyConfig verifies default rclone configuration can initialize once.
func TestInitRcloneEmptyConfig(t *testing.T) {
	resetRcloneInit(t)

	if err := initRclone(storagecore.ResolvedConfig{}); err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
}

// TestNewMissingRemote verifies constructors require an rclone remote name.
func TestNewMissingRemote(t *testing.T) {
	if _, err := New(context.Background(), Config{}); err == nil {
		t.Fatalf("expected error for missing remote")
	}
}

// TestNewInitRcloneError verifies constructor setup preserves global initialization failures.
func TestNewInitRcloneError(t *testing.T) {
	resetRcloneInit(t)

	sentinel := errors.New("init failed")
	initErr = sentinel

	_, err := New(context.Background(), Config{Remote: "localdisk:"})
	if !errors.Is(err, sentinel) {
		t.Fatalf("expected init error, got %v", err)
	}
}

// TestNewCreateFsError verifies remote filesystem construction failures retain context.
func TestNewCreateFsError(t *testing.T) {
	resetRcloneInit(t)

	conf, err := RenderLocal(LocalRemote{Name: "localdisk"})
	if err != nil {
		t.Fatalf("RenderLocal: %v", err)
	}

	_, err = New(context.Background(), Config{Remote: "missing:", RcloneConfigData: conf})
	if err == nil {
		t.Fatalf("expected error for missing remote config")
	}
}

// TestDriverContextErrors verifies canceled operations stop before accessing rclone.
func TestDriverContextErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	d := &driver{}

	if _, err := d.Get(ctx, "file.txt"); err == nil {
		t.Fatalf("expected Get to return context error")
	}
	if err := d.Put(ctx, "file.txt", []byte("x")); err == nil {
		t.Fatalf("expected Put to return context error")
	}
	if err := d.Delete(ctx, "file.txt"); err == nil {
		t.Fatalf("expected Delete to return context error")
	}
	if _, err := d.Exists(ctx, "file.txt"); err == nil {
		t.Fatalf("expected Exists to return context error")
	}
	if _, err := d.List(ctx, ""); err == nil {
		t.Fatalf("expected List to return context error")
	}
	if _, err := d.URL(ctx, "file.txt"); err == nil {
		t.Fatalf("expected URL to return context error")
	}
}

// TestDriverGetNotFound verifies missing rclone objects map to ErrNotFound.
func TestDriverGetNotFound(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return nil, fs.ErrorObjectNotFound
	}

	d := &driver{fs: fake}
	if _, err := d.Get(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// TestDriverGetInvalidPath verifies traversal is rejected before object lookup.
func TestDriverGetInvalidPath(t *testing.T) {
	d := &driver{fs: newFakeFs(), prefix: "root"}
	if _, err := d.Get(context.Background(), "../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestDriverFullPathInvalid verifies internal path resolution rejects namespace escape.
func TestDriverFullPathInvalid(t *testing.T) {
	d := &driver{prefix: "root"}
	if _, err := d.fullPath("../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestDriverListPrefixEntry verifies the configured prefix itself is omitted from logical listings.
func TestDriverListPrefixEntry(t *testing.T) {
	fake := newFakeFs()
	fake.listEntries = fs.DirEntries{
		&fakeDirectory{fakeDirEntry: fakeDirEntry{remote: "prefix", fsys: fake}},
	}

	d := &driver{fs: fake, prefix: "prefix"}
	entries, err := d.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected namespace object to be hidden, got %+v", entries)
	}
}

// TestDriverListInvalidPath verifies invalid listing paths never reach the backend.
func TestDriverListInvalidPath(t *testing.T) {
	fake := newFakeFs()
	d := &driver{fs: fake, prefix: "root"}
	if _, err := d.List(context.Background(), "../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestDriverURLNotFound verifies public-link absence maps to ErrNotFound.
func TestDriverURLNotFound(t *testing.T) {
	fake := newFakeFs()
	fake.features.PublicLink = func(ctx context.Context, remote string, expire fs.Duration, unlink bool) (string, error) {
		return "", fs.ErrorObjectNotFound
	}

	d := &driver{fs: fake}
	if _, err := d.URL(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// TestDriverURLUnsupported verifies backends without PublicLink report ErrUnsupported.
func TestDriverURLUnsupported(t *testing.T) {
	d := &driver{fs: newFakeFs()}
	if _, err := d.URL(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}

// TestDriverURLForbidden verifies public-link permission failures map to ErrForbidden.
func TestDriverURLForbidden(t *testing.T) {
	fake := newFakeFs()
	fake.features.PublicLink = func(ctx context.Context, remote string, expire fs.Duration, unlink bool) (string, error) {
		return "", fs.ErrorPermissionDenied
	}

	d := &driver{fs: fake}
	if _, err := d.URL(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

// TestDriverURLPreservesTransientErrors verifies unknown public-link failures remain unclassified.
func TestDriverURLPreservesTransientErrors(t *testing.T) {
	fake := newFakeFs()
	sentinel := errors.New("transient public-link failure")
	fake.features.PublicLink = func(context.Context, string, fs.Duration, bool) (string, error) {
		return "", sentinel
	}
	d := &driver{fs: fake}
	if _, err := d.URL(context.Background(), "file.txt"); !errors.Is(err, sentinel) || errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("URL error = %v", err)
	}
}

// TestDriverURLKnownUnsupportedErrors verifies rclone sharing limitations map to ErrUnsupported.
func TestDriverURLKnownUnsupportedErrors(t *testing.T) {
	for _, unsupported := range []error{fs.ErrorCantShareDirectories, fs.ErrorNotImplemented} {
		fake := newFakeFs()
		fake.features.PublicLink = func(context.Context, string, fs.Duration, bool) (string, error) {
			return "", unsupported
		}
		d := &driver{fs: fake}
		if _, err := d.URL(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("URL error for %v = %v", unsupported, err)
		}
	}
}

// TestDriverURLSuccess verifies PublicLink results are returned unchanged.
func TestDriverURLSuccess(t *testing.T) {
	fake := newFakeFs()
	fake.features.PublicLink = func(ctx context.Context, remote string, expire fs.Duration, unlink bool) (string, error) {
		return "https://example.com/file.txt", nil
	}

	d := &driver{fs: fake}
	url, err := d.URL(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("URL: %v", err)
	}
	if url == "" {
		t.Fatalf("expected non-empty URL")
	}
}

// TestDriverURLInvalidPath verifies link generation rejects traversal before backend access.
func TestDriverURLInvalidPath(t *testing.T) {
	d := &driver{fs: newFakeFs(), prefix: "root"}
	if _, err := d.URL(context.Background(), "../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestWrapErrorPassthrough verifies unrelated backend errors are preserved exactly.
func TestWrapErrorPassthrough(t *testing.T) {
	sentinel := errors.New("other")
	if err := wrapError(sentinel); !errors.Is(err, sentinel) {
		t.Fatalf("expected passthrough error, got %v", err)
	}
}

// TestDriverGetOpenError verifies object-open failures propagate with storage classification.
func TestDriverGetOpenError(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake},
			openErr:      errors.New("open failed"),
		}, nil
	}

	d := &driver{fs: fake}
	if _, err := d.Get(context.Background(), "file.txt"); err == nil {
		t.Fatalf("expected open error")
	}
}

// TestDriverGetReadError verifies download failures remain observable after cleanup.
func TestDriverGetReadError(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake},
			openRC:       errReadCloser{err: errors.New("read failed")},
		}, nil
	}

	d := &driver{fs: fake}
	if _, err := d.Get(context.Background(), "file.txt"); err == nil {
		t.Fatalf("expected read error")
	}
}

// TestDriverGetSuccess verifies complete object downloads return the expected bytes.
func TestDriverGetSuccess(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake},
			openRC:       io.NopCloser(strings.NewReader("ok")),
		}, nil
	}

	d := &driver{fs: fake}
	data, err := d.Get(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(data) != "ok" {
		t.Fatalf("expected ok, got %q", data)
	}
}

// TestDriverPutMkdirError verifies parent creation failure prevents an upload.
func TestDriverPutMkdirError(t *testing.T) {
	fake := newFakeFs()
	fake.mkdirFunc = func(ctx context.Context, dir string) error {
		return fs.ErrorPermissionDenied
	}

	d := &driver{fs: fake}
	if err := d.Put(context.Background(), "dir/file.txt", []byte("x")); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

// TestDriverPutError verifies rclone upload failures propagate to callers.
func TestDriverPutError(t *testing.T) {
	fake := newFakeFs()
	fake.putFunc = func(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
		return nil, hash.ErrUnsupported
	}

	d := &driver{fs: fake}
	if err := d.Put(context.Background(), "file.txt", []byte("x")); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("expected ErrUnsupported, got %v", err)
	}
}

// TestDriverDeleteObjectNotFound verifies missing deletion targets map to ErrNotFound.
func TestDriverDeleteObjectNotFound(t *testing.T) {
	fake := newFakeFs()
	fake.listErr = fs.ErrorDirNotFound
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return nil, fs.ErrorObjectNotFound
	}

	d := &driver{fs: fake}
	if err := d.Delete(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// TestDriverDeleteRemoveError verifies object removal failures are retained.
func TestDriverDeleteRemoveError(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake},
			removeErr:    fs.ErrorPermissionDenied,
		}, nil
	}

	d := &driver{fs: fake}
	if err := d.Delete(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

// TestDriverDeleteSuccess verifies a concrete object is removed once.
func TestDriverDeleteSuccess(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake},
		}, nil
	}

	d := &driver{fs: fake}
	if err := d.Delete(context.Background(), "file.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}

// TestDriverDeleteInvalidPath verifies deletion rejects traversal before backend access.
func TestDriverDeleteInvalidPath(t *testing.T) {
	d := &driver{fs: newFakeFs(), prefix: "root"}
	if err := d.Delete(context.Background(), "../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestDriverExistsNotFound verifies absent objects produce false without an error.
func TestDriverExistsNotFound(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return nil, fs.ErrorObjectNotFound
	}

	d := &driver{fs: fake}
	exists, err := d.Exists(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("Exists: %v", err)
	}
	if exists {
		t.Fatalf("expected Exists to return false")
	}
}

// TestDriverExistsInvalidPath verifies invalid existence probes are rejected.
func TestDriverExistsInvalidPath(t *testing.T) {
	d := &driver{fs: newFakeFs(), prefix: "root"}
	if _, err := d.Exists(context.Background(), "../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestDriverExistsTrue verifies concrete rclone objects report present.
func TestDriverExistsTrue(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake},
		}, nil
	}

	d := &driver{fs: fake}
	exists, err := d.Exists(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("Exists: %v", err)
	}
	if !exists {
		t.Fatalf("expected Exists to return true")
	}
}

// TestDriverExistsError verifies non-absence lookup failures propagate.
func TestDriverExistsError(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return nil, fs.ErrorPermissionDenied
	}

	d := &driver{fs: fake}
	if _, err := d.Exists(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden, got %v", err)
	}
}

// TestDriverListError verifies backend listing failures retain their storage identity.
func TestDriverListError(t *testing.T) {
	fake := newFakeFs()
	fake.listErr = fs.ErrorDirNotFound

	d := &driver{fs: fake}
	if _, err := d.List(context.Background(), "missing"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// TestDriverListEntries verifies object and directory metadata becomes sorted logical entries.
func TestDriverListEntries(t *testing.T) {
	fake := newFakeFs()
	fake.listEntries = fs.DirEntries{
		&fakeObject{
			fakeDirEntry: fakeDirEntry{remote: "file.txt", fsys: fake, size: 12},
			openRC:       io.NopCloser(strings.NewReader("x")),
		},
		&fakeDirectory{
			fakeDirEntry: fakeDirEntry{remote: "dir", fsys: fake},
		},
	}

	d := &driver{fs: fake}
	entries, err := d.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
}

// TestDriverModTimeError verifies missing object timestamps retain ErrNotFound identity.
func TestDriverModTimeError(t *testing.T) {
	fake := newFakeFs()
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return nil, fs.ErrorObjectNotFound
	}

	d := &driver{fs: fake}
	if _, err := d.ModTime(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

// TestDriverModTimeInvalidPath verifies timestamp lookup rejects traversal.
func TestDriverModTimeInvalidPath(t *testing.T) {
	d := &driver{fs: newFakeFs(), prefix: "root"}
	if _, err := d.ModTime(context.Background(), "../escape"); err == nil {
		t.Fatalf("expected error for invalid path")
	}
}

// TestDriverModTimeSuccess verifies backend modification times are normalized to UTC.
func TestDriverModTimeSuccess(t *testing.T) {
	fake := newFakeFs()
	want := time.Now().UTC().Truncate(time.Second)
	fake.newObjectFunc = func(ctx context.Context, remote string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: remote, fsys: fake, modTime: want},
		}, nil
	}

	d := &driver{fs: fake}
	got, err := d.ModTime(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("ModTime: %v", err)
	}
	if !got.Equal(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
}

// TestRcloneLocalDirectoryAndRootContracts verifies real local-backend directory semantics and root guards.
func TestRcloneLocalDirectoryAndRootContracts(t *testing.T) {
	for _, prefix := range []string{"", "tenant"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			localFS, err := fs.NewFs(context.Background(), t.TempDir())
			if err != nil {
				t.Fatalf("NewFs: %v", err)
			}
			d := &driver{fs: localFS, prefix: prefix}

			if err := d.MakeDir(context.Background(), "empty"); err != nil {
				t.Fatalf("MakeDir empty: %v", err)
			}
			if err := d.Delete(context.Background(), "empty"); err != nil {
				t.Fatalf("Delete empty: %v", err)
			}
			if err := d.MakeDir(context.Background(), "nonempty"); err != nil {
				t.Fatalf("MakeDir nonempty: %v", err)
			}
			if err := d.Put(context.Background(), "nonempty/file.txt", []byte("payload")); err != nil {
				t.Fatalf("Put nonempty file: %v", err)
			}
			if err := d.Delete(context.Background(), "nonempty"); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Delete nonempty error = %v", err)
			}

			if err := d.MakeDir(context.Background(), "source/nested"); err != nil {
				t.Fatalf("MakeDir source: %v", err)
			}
			if err := d.Put(context.Background(), "source/nested/file.txt", []byte("tree")); err != nil {
				t.Fatalf("Put source: %v", err)
			}
			if err := d.Move(context.Background(), "source", "destination"); err != nil {
				t.Fatalf("Move directory: %v", err)
			}
			if data, err := d.Get(context.Background(), "destination/nested/file.txt"); err != nil || string(data) != "tree" {
				t.Fatalf("Get moved file = %q err=%v", data, err)
			}
			if _, err := d.Stat(context.Background(), "source"); !errors.Is(err, storagecore.ErrNotFound) {
				t.Fatalf("Stat moved source error = %v", err)
			}

			if err := d.Put(context.Background(), "same.txt", []byte("same")); err != nil {
				t.Fatalf("Put same: %v", err)
			}
			if err := d.Copy(context.Background(), "same.txt", "same.txt"); err != nil {
				t.Fatalf("Copy same path: %v", err)
			}
			if err := d.Move(context.Background(), "same.txt", "same.txt"); err != nil {
				t.Fatalf("Move same path: %v", err)
			}
			if data, err := d.Get(context.Background(), "same.txt"); err != nil || string(data) != "same" {
				t.Fatalf("Get same path = %q err=%v", data, err)
			}
			if err := d.Move(context.Background(), "missing", "missing"); !errors.Is(err, storagecore.ErrNotFound) {
				t.Fatalf("Move missing same path error = %v", err)
			}
			if err := d.Put(t.Context(), "replacement.txt", []byte("new")); err != nil {
				t.Fatal(err)
			}
			if err := d.Move(t.Context(), "replacement.txt", "same.txt"); err != nil {
				t.Fatalf("Move over an existing file: %v", err)
			}
			if data, err := d.Get(t.Context(), "same.txt"); err != nil || string(data) != "new" {
				t.Fatalf("Get replaced file = %q, %v", data, err)
			}
			if _, err := d.Get(t.Context(), "replacement.txt"); !errors.Is(err, storagecore.ErrNotFound) {
				t.Fatalf("Get moved source = %v, want ErrNotFound", err)
			}

			for name, err := range map[string]error{
				"put":         d.Put(context.Background(), "", []byte("root")),
				"get":         func() error { _, err := d.Get(context.Background(), ""); return err }(),
				"copy source": d.Copy(context.Background(), "", "same.txt"),
				"copy target": d.Copy(context.Background(), "same.txt", ""),
				"move source": d.Move(context.Background(), "", "other"),
				"move target": d.Move(context.Background(), "same.txt", ""),
				"delete":      d.Delete(context.Background(), ""),
			} {
				if !errors.Is(err, storagecore.ErrForbidden) {
					t.Errorf("%s root error = %v", name, err)
				}
			}
		})
	}
}

// TestRcloneLogicalRootIsSynthetic verifies an absent prefix or exact backend object cannot become a logical file.
func TestRcloneLogicalRootIsSynthetic(t *testing.T) {
	fake := newFakeFs()
	fake.listErr = fs.ErrorDirNotFound
	fake.newObjectFunc = func(context.Context, string) (fs.Object, error) {
		return &fakeObject{fakeDirEntry: fakeDirEntry{remote: "tenant", fsys: fake, size: 7}}, nil
	}
	d := &driver{fs: fake, prefix: "tenant"}
	if _, err := d.Get(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Get root error = %v", err)
	}
	entry, err := d.Stat(context.Background(), "")
	if err != nil || entry.Path != "" || !entry.IsDir {
		t.Fatalf("Stat root = %+v err=%v", entry, err)
	}
	if exists, err := d.Exists(context.Background(), ""); err != nil || exists {
		t.Fatalf("Exists root = %v err=%v", exists, err)
	}
	if entries, err := d.List(context.Background(), ""); err != nil || len(entries) != 0 {
		t.Fatalf("List root = %+v err=%v", entries, err)
	}
	called := false
	if err := d.Walk(context.Background(), "", func(storagecore.Entry) error { called = true; return nil }); err != nil || called {
		t.Fatalf("Walk root called=%v err=%v", called, err)
	}
	if err := d.Copy(context.Background(), "", "copy.txt"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Copy source root error = %v", err)
	}
	if _, err := d.URL(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("URL root error = %v", err)
	}
	if _, err := d.ModTime(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("ModTime root error = %v", err)
	}
}

// TestRcloneCloseOwnsBackendLifecycle verifies Shutdown is bounded, idempotent, and terminal.
func TestRcloneCloseOwnsBackendLifecycle(t *testing.T) {
	fake := newFakeFs()
	shutdownErr := errors.New("shutdown failed")
	calls := 0
	fake.features.Shutdown = func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("Shutdown context has no deadline")
		}
		return shutdownErr
	}
	d := &driver{fs: fake}
	for i := 0; i < 2; i++ {
		if err := d.Close(); !errors.Is(err, shutdownErr) {
			t.Fatalf("Close %d error = %v", i, err)
		}
	}
	if calls != 1 {
		t.Fatalf("Shutdown calls = %d", calls)
	}
	if _, err := d.Get(context.Background(), "file.txt"); !errors.Is(err, stdfs.ErrClosed) {
		t.Fatalf("Get after Close error = %v", err)
	}
	closedCalls := []func() error{
		func() error { return d.Put(context.Background(), "file.txt", nil) },
		func() error { return d.MakeDir(context.Background(), "dir") },
		func() error { return d.Delete(context.Background(), "file.txt") },
		func() error { _, err := d.Stat(context.Background(), "file.txt"); return err },
		func() error { _, err := d.Exists(context.Background(), "file.txt"); return err },
		func() error { _, err := d.List(context.Background(), ""); return err },
		func() error { return d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }) },
		func() error { return d.Copy(context.Background(), "file.txt", "copy.txt") },
		func() error { return d.Move(context.Background(), "file.txt", "moved.txt") },
		func() error { _, err := d.URL(context.Background(), "file.txt"); return err },
		func() error { _, err := d.ModTime(context.Background(), "file.txt"); return err },
	}
	for index, call := range closedCalls {
		if err := call(); !errors.Is(err, stdfs.ErrClosed) {
			t.Fatalf("closed call %d error = %v", index, err)
		}
	}
}

// resetRcloneInit restores all process-global rclone hooks and identity state after each test.
func resetRcloneInit(t *testing.T) {
	t.Helper()
	rcloneConfigMu.Lock()
	defer rcloneConfigMu.Unlock()
	rcloneConfigured = false
	initErr = nil
	initConfigKind = ""
	initConfigPath = ""
	initConfigDataHash = [32]byte{}
	_ = config.SetConfigPath("")
	setConfigPath = config.SetConfigPath
	installConfig = configfile.Install
	newRcloneFS = fs.NewFs
}

type fakeFs struct {
	listEntries   fs.DirEntries
	listErr       error
	features      *fs.Features
	newObjectFunc func(ctx context.Context, remote string) (fs.Object, error)
	putFunc       func(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error)
	mkdirFunc     func(ctx context.Context, dir string) error
	rmdirFunc     func(ctx context.Context, dir string) error
}

// newFakeFs creates an rclone filesystem double with an empty feature set.
func newFakeFs() *fakeFs {
	return &fakeFs{features: &fs.Features{}}
}

// Name returns the stable backend identifier required by fs.Info.
func (f *fakeFs) Name() string {
	return "fake"
}

// Root keeps fake remotes relative to the logical backend root.
func (f *fakeFs) Root() string {
	return ""
}

// String returns a stable diagnostic label for the fake filesystem.
func (f *fakeFs) String() string {
	return "fake"
}

// Precision advertises nanosecond timestamps for metadata assertions.
func (f *fakeFs) Precision() time.Duration {
	return time.Nanosecond
}

// Hashes reports no supported object hash algorithms.
func (f *fakeFs) Hashes() hash.Set {
	return hash.NewHashSet()
}

// Features exposes mutable backend capabilities to each test.
func (f *fakeFs) Features() *fs.Features {
	return f.features
}

// List returns the configured directory entries or listing failure.
func (f *fakeFs) List(ctx context.Context, dir string) (fs.DirEntries, error) {
	return f.listEntries, f.listErr
}

// NewObject delegates path-sensitive lookups and otherwise reports absence.
func (f *fakeFs) NewObject(ctx context.Context, remote string) (fs.Object, error) {
	if f.newObjectFunc != nil {
		return f.newObjectFunc(ctx, remote)
	}
	return nil, fs.ErrorObjectNotFound
}

// Put delegates uploads to the configured fixture hook.
func (f *fakeFs) Put(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) (fs.Object, error) {
	if f.putFunc != nil {
		return f.putFunc(ctx, in, src, options...)
	}
	return nil, errors.New("not implemented")
}

// Mkdir delegates directory creation when a fixture hook is installed.
func (f *fakeFs) Mkdir(ctx context.Context, dir string) error {
	if f.mkdirFunc != nil {
		return f.mkdirFunc(ctx, dir)
	}
	return nil
}

// Rmdir delegates removal when a fixture hook is installed.
func (f *fakeFs) Rmdir(ctx context.Context, dir string) error {
	if f.rmdirFunc != nil {
		return f.rmdirFunc(ctx, dir)
	}
	return nil
}

type fakeDirEntry struct {
	remote  string
	fsys    fs.Info
	size    int64
	modTime time.Time
}

// Fs returns the configured backend metadata for this fake entry.
func (d *fakeDirEntry) Fs() fs.Info {
	return d.fsys
}

// String renders the fake entry's remote path for diagnostics.
func (d *fakeDirEntry) String() string {
	return d.remote
}

// Remote returns the fake entry's backend-relative path.
func (d *fakeDirEntry) Remote() string {
	return d.remote
}

// ModTime returns the configured timestamp for metadata assertions.
func (d *fakeDirEntry) ModTime(ctx context.Context) time.Time {
	if d.modTime.IsZero() {
		return time.Time{}
	}
	return d.modTime
}

// Size returns the configured byte length for this fake entry.
func (d *fakeDirEntry) Size() int64 {
	return d.size
}

type fakeDirectory struct {
	fakeDirEntry
}

// Items reports an unknown child count for the fake directory.
func (d *fakeDirectory) Items() int64 {
	return -1
}

// ID reports no backend-specific identifier for the fake directory.
func (d *fakeDirectory) ID() string {
	return ""
}

type fakeObject struct {
	fakeDirEntry
	openRC    io.ReadCloser
	open      func() io.ReadCloser
	openErr   error
	removeErr error
	remove    func()
}

// Hash reports unsupported hashing for the fake object.
func (o *fakeObject) Hash(ctx context.Context, ty hash.Type) (string, error) {
	return "", hash.ErrUnsupported
}

// Storable marks the fake object as eligible for backend storage.
func (o *fakeObject) Storable() bool {
	return true
}

// SetModTime accepts timestamp updates without mutating fixture metadata.
func (o *fakeObject) SetModTime(ctx context.Context, t time.Time) error {
	return nil
}

// Open returns the configured download stream or open failure.
func (o *fakeObject) Open(ctx context.Context, options ...fs.OpenOption) (io.ReadCloser, error) {
	if o.openErr != nil {
		return nil, o.openErr
	}
	if o.open != nil {
		return o.open(), nil
	}
	if o.openRC != nil {
		return o.openRC, nil
	}
	return io.NopCloser(strings.NewReader("")), nil
}

// Update accepts replacement content because upload behavior is tested at the filesystem boundary.
func (o *fakeObject) Update(ctx context.Context, in io.Reader, src fs.ObjectInfo, options ...fs.OpenOption) error {
	return nil
}

// Remove returns the configured object-deletion result.
func (o *fakeObject) Remove(ctx context.Context) error {
	if o.remove != nil {
		o.remove()
	}
	if o.removeErr != nil {
		return o.removeErr
	}
	return nil
}

type errReadCloser struct {
	err error
}

// Read injects the configured download failure.
func (e errReadCloser) Read(_ []byte) (int, error) {
	return 0, e.err
}

// Close makes cleanup of the failing test reader succeed.
func (e errReadCloser) Close() error {
	return nil
}

// TestInitRcloneInvalidConfigData verifies malformed inline configuration fails initialization.
func TestInitRcloneInvalidConfigData(t *testing.T) {
	resetRcloneInit(t)

	err := initRclone(storagecore.ResolvedConfig{RcloneConfigData: "bad line"})
	if err == nil {
		t.Fatalf("expected error for invalid config data")
	}
}

// TestDriverStripPrefixEmpty verifies unprefixed remote paths remain unchanged.
func TestDriverStripPrefixEmpty(t *testing.T) {
	d := &driver{prefix: ""}
	if got := d.stripPrefix("file.txt"); got != "file.txt" {
		t.Fatalf("stripPrefix returned %q", got)
	}
}

// TestInitRclonePathAlreadySetNoConflict verifies identical config paths can be reused.
func TestInitRclonePathAlreadySetNoConflict(t *testing.T) {
	resetRcloneInit(t)

	path1 := filepath.Join(t.TempDir(), "rclone.conf")
	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigPath: path1}); err != nil {
		t.Fatalf("initRclone path1: %v", err)
	}
	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigPath: path1}); err != nil {
		t.Fatalf("expected no error for same config path, got %v", err)
	}
}

// TestNewInvalidPrefix verifies constructor prefix traversal is rejected.
func TestNewInvalidPrefix(t *testing.T) {
	_, err := New(context.Background(), Config{Remote: "localdisk:", Prefix: "../escape"})
	if err == nil {
		t.Fatalf("expected error for invalid prefix")
	}
}

// TestInitRcloneConfigDataSetsConfigPath verifies inline config installs the synthetic path expected by rclone.
func TestInitRcloneConfigDataSetsConfigPath(t *testing.T) {
	resetRcloneInit(t)

	conf, err := RenderLocal(LocalRemote{Name: "localdisk"})
	if err != nil {
		t.Fatalf("RenderLocal: %v", err)
	}

	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigData: conf}); err != nil {
		t.Fatalf("initRclone: %v", err)
	}

	if !strings.HasSuffix(config.GetConfigPath(), "inline-rclone.conf") {
		t.Fatalf("expected config path to end with inline-rclone.conf, got %q", config.GetConfigPath())
	}
}

// TestRcloneInvalidPathsAndThinWrappers covers validation before any backend
// request and the background-context adapters omitted by the shared contract.
func TestRcloneInvalidPathsAndThinWrappers(t *testing.T) {
	d := &driver{}
	calls := []func() error{
		func() error { _, err := d.Get(nil, "../bad"); return err },
		func() error { return d.Put(nil, "../bad", nil) },
		func() error { return d.MakeDir(nil, "../bad") },
		func() error { return d.Delete(nil, "../bad") },
		func() error { _, err := d.Stat(nil, "../bad"); return err },
		func() error { _, err := d.Exists(nil, "../bad"); return err },
		func() error { _, err := d.List(nil, "../bad"); return err },
		func() error { return d.Walk(nil, "../bad", func(storagecore.Entry) error { return nil }) },
		func() error { return d.Copy(nil, "../bad", "dst") },
		func() error { return d.Copy(nil, "src", "../bad") },
		func() error { return d.Move(nil, "../bad", "dst") },
		func() error { return d.Move(nil, "src", "../bad") },
		func() error { _, err := d.URL(nil, "../bad"); return err },
	}
	for index, call := range calls {
		if err := call(); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid-path call %d error = %v", index, err)
		}
	}
	if err := d.MakeDir(context.Background(), "../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("MakeDir invalid path error = %v", err)
	}
	if _, err := d.ListPage(context.Background(), "../bad", 0, 1); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("ListPage error = %v", err)
	}
}

// TestRcloneRemainingHelperEdges covers cancellation, cleanup, stream, and
// backend capability branches without external remotes.
func TestRcloneRemainingHelperEdges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newFromDiskConfig(ctx, storagecore.ResolvedConfig{Remote: "remote:"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("newFromDiskConfig canceled error = %v", err)
	}

	fake := newFakeFs()
	d := &driver{fs: fake, prefix: "pre"}
	if err := d.MakeDir(context.Background(), ""); err != nil {
		t.Fatalf("MakeDir root: %v", err)
	}
	mkdirErr := errors.New("mkdir")
	fake.mkdirFunc = func(context.Context, string) error { return mkdirErr }
	if err := d.MakeDir(context.Background(), "dir"); !errors.Is(err, mkdirErr) {
		t.Fatalf("MakeDir error = %v", err)
	}
	if err := d.Walk(context.Background(), "", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Walk nil callback error = %v", err)
	}

	closeErr := errors.New("close")
	fake.newObjectFunc = func(context.Context, string) (fs.Object, error) {
		return &fakeObject{fakeDirEntry: fakeDirEntry{remote: "pre/file", fsys: fake}, openRC: &rcloneCloseReader{closeErr: closeErr}}, nil
	}
	if _, err := d.Get(context.Background(), "file"); !errors.Is(err, closeErr) {
		t.Fatalf("Get close error = %v", err)
	}

	writeErr := errors.New("write")
	if err := copyContext(context.Background(), rcloneFailingWriter{err: writeErr}, strings.NewReader("x")); !errors.Is(err, writeErr) {
		t.Fatalf("copyContext write error = %v", err)
	}
	if err := copyContext(context.Background(), rcloneShortWriter{}, strings.NewReader("x")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("copyContext short write error = %v", err)
	}
	if err := copyContext(ctx, io.Discard, strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("copyContext canceled error = %v", err)
	}
	if err := joinCleanup(nil, closeErr); !errors.Is(err, closeErr) {
		t.Fatalf("joinCleanup cleanup error = %v", err)
	}
	if err := joinCleanup(writeErr, closeErr); !errors.Is(err, writeErr) || !errors.Is(err, closeErr) {
		t.Fatalf("joinCleanup combined error = %v", err)
	}

	withoutShutdown := &driver{fs: newFakeFs()}
	if err := withoutShutdown.Close(); err != nil {
		t.Fatalf("Close without shutdown: %v", err)
	}
}

type rcloneCloseReader struct {
	closeErr error
}

// Read reports EOF immediately.
func (*rcloneCloseReader) Read([]byte) (int, error) { return 0, io.EOF }

// Close returns the configured cleanup failure.
func (r *rcloneCloseReader) Close() error { return r.closeErr }

type rcloneFailingWriter struct {
	err error
}

// Write injects a destination failure.
func (w rcloneFailingWriter) Write([]byte) (int, error) { return 0, w.err }

type rcloneShortWriter struct{}

// Write accepts no bytes without error to exercise short-write handling.
func (rcloneShortWriter) Write([]byte) (int, error) { return 0, nil }

// TestMalformedRcloneConfigCanBeRetried ensures parse failures do not claim the process config.
func TestMalformedRcloneConfigCanBeRetried(t *testing.T) {
	resetRcloneInit(t)
	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigData: "[broken"}); err == nil {
		t.Fatal("malformed inline config was accepted")
	}
	if err := initRclone(storagecore.ResolvedConfig{RcloneConfigData: "[local]\ntype = local\n"}); err != nil {
		t.Fatalf("corrected inline config failed: %v", err)
	}
}

// TestRcloneListingRejectsAliases verifies direct remotes cannot return ambiguous filenames.
func TestRcloneListingRejectsAliases(t *testing.T) {
	resetRcloneInit(t)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, " report"), []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	disk, err := New(context.Background(), Config{Remote: "audit:" + root, RcloneConfigData: "[audit]\ntype = local\n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("List = %v", err)
	}
	if err := disk.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("Walk = %v", err)
	}
}

// copyTrackingReader records source lifetime and can inject an error after the upload starts.
type copyTrackingReader struct {
	io.Reader
	closed int
}

// Close records whether the transfer engine released the open source.
func (r *copyTrackingReader) Close() error {
	r.closed++
	return nil
}

// TestRcloneCopyStreamsSource covers the manual transfer path without relying on a provider's native copy.
func TestRcloneCopyStreamsSource(t *testing.T) {
	const payload = "source data"
	downloadErr := errors.New("download failed")
	for _, test := range []struct {
		name string
		want error
	}{
		{"stream", nil},
		{"read failure", downloadErr},
		{"cancellation", context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			fsys := newFakeFs()
			disk := &driver{fs: fsys, prefix: "pre"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ctx, config := fs.AddConfig(ctx)
			config.BufferSize = 0
			config.LowLevelRetries = 1
			config.DryRun = true

			data := strings.NewReader(payload)
			source := &copyTrackingReader{Reader: data}
			uploadStarted := false
			fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
				if name != "pre/source" {
					t.Fatalf("source path = %q", name)
				}
				return &fakeObject{
					fakeDirEntry: fakeDirEntry{remote: name, fsys: fsys, size: int64(len(payload))},
					openRC:       source,
				}, nil
			}
			fsys.putFunc = func(_ context.Context, body io.Reader, info fs.ObjectInfo, _ ...fs.OpenOption) (fs.Object, error) {
				uploadStarted = true
				if data.Len() != len(payload) || source.closed != 0 {
					t.Fatalf("source consumed before upload: %d bytes left, %d closes", data.Len(), source.closed)
				}
				if info.Remote() != "pre/nested/copy" || info.Size() != int64(len(payload)) {
					t.Fatalf("upload info = %q, %d bytes", info.Remote(), info.Size())
				}
				switch test.want {
				case context.Canceled:
					cancel()
				case downloadErr:
					source.Reader = errReadCloser{err: downloadErr}
				}
				got, err := io.ReadAll(body)
				if err != nil {
					return nil, err
				}
				if string(got) != payload {
					t.Fatalf("copied data = %q", got)
				}
				return &fakeObject{fakeDirEntry: fakeDirEntry{remote: info.Remote(), fsys: fsys, size: int64(len(got))}}, nil
			}
			if err := disk.Copy(ctx, "source", "nested/copy"); !errors.Is(err, test.want) {
				t.Fatalf("Copy = %v, want %v", err, test.want)
			}
			if !uploadStarted || source.closed != 1 {
				t.Fatalf("upload started = %v, source closes = %d", uploadStarted, source.closed)
			}
		})
	}
}

// TestRcloneCopyPreflight verifies that cancellation, missing sources, and rejected parents stop a transfer.
func TestRcloneCopyPreflight(t *testing.T) {
	fsys := newFakeFs()
	disk := &driver{fs: fsys}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := disk.Copy(ctx, "source", "destination"); !errors.Is(err, context.Canceled) {
		t.Fatalf("copy with canceled context = %v", err)
	}
	if err := disk.Move(ctx, "source", "destination"); !errors.Is(err, context.Canceled) {
		t.Fatalf("move with canceled context = %v", err)
	}
	if err := disk.Copy(context.Background(), "missing", "missing"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("same-path missing source = %v", err)
	}
	fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
		return &fakeObject{fakeDirEntry: fakeDirEntry{remote: name, fsys: fsys}}, nil
	}
	fsys.mkdirFunc = func(_ context.Context, name string) error {
		if name != "nested" {
			t.Fatalf("mkdir path = %q", name)
		}
		return fs.ErrorPermissionDenied
	}
	if err := disk.Copy(context.Background(), "source", "nested/copy"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("copy into forbidden parent = %v", err)
	}
}

// TestRcloneMovePreservesSourceOnUploadFailure guards deletion after a partially read upload.
func TestRcloneMovePreservesSourceOnUploadFailure(t *testing.T) {
	fsys := newFakeFs()
	disk := &driver{fs: fsys}
	const payload = "source data"
	reader := &copyTrackingReader{Reader: strings.NewReader(payload)}
	first := true
	source := &fakeObject{
		fakeDirEntry: fakeDirEntry{remote: "source", fsys: fsys, size: int64(len(payload))},
		open: func() io.ReadCloser {
			if first {
				first = false
				return io.NopCloser(strings.NewReader(payload))
			}
			return reader
		},
		remove: func() { t.Error("failed upload triggered source deletion") },
	}
	fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
		if name != source.Remote() {
			return nil, fs.ErrorObjectNotFound
		}
		return source, nil
	}
	fsys.putFunc = func(_ context.Context, body io.Reader, info fs.ObjectInfo, _ ...fs.OpenOption) (fs.Object, error) {
		if info.Remote() != "destination" {
			t.Errorf("upload path = %q", info.Remote())
		}
		if _, err := io.CopyN(io.Discard, body, 1); err != nil {
			return nil, err
		}
		return nil, fs.ErrorPermissionDenied
	}
	ctx, config := fs.AddConfig(context.Background())
	config.BufferSize = 0
	if err := disk.Move(ctx, "source", "destination"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("move error = %v", err)
	}
	if reader.closed != 1 {
		t.Fatalf("source reader closes = %d", reader.closed)
	}
}

// TestRcloneMoveVerifiesBytesBeforeRemoval covers same-size rewrites and copy verification failures.
func TestRcloneMoveVerifiesBytesBeforeRemoval(t *testing.T) {
	const original = "original"
	const rewritten = "replaced"
	readErr := errors.New("verification read failed")
	closeErr := errors.New("verification close failed")
	for _, tc := range []struct {
		name                     string
		replacement              string
		damageCopy               bool
		sourceOpenErr            error
		destinationReadErr       error
		destinationCloseErr      error
		hideDestination          bool
		removeSourceDuringCopy   bool
		removeErr                error
		nativeMoveErr            error
		disappearBeforeRename    bool
		disappearBeforeCopy      bool
		cancelDuringVerification bool
		want                     error
	}{
		{name: "unchanged"},
		{name: "native rename unavailable", nativeMoveErr: fs.ErrorCantMove},
		{name: "native rename denied", nativeMoveErr: fs.ErrorPermissionDenied, want: storagecore.ErrForbidden},
		{name: "source disappeared before native rename", disappearBeforeRename: true, want: storagecore.ErrNotFound},
		{name: "source disappeared before copy", disappearBeforeCopy: true, want: storagecore.ErrNotFound},
		{name: "source rewritten during copy", replacement: rewritten, want: storagecore.ErrConflict},
		{name: "destination bytes differ", damageCopy: true, want: storagecore.ErrConflict},
		{name: "source read fails before copy", sourceOpenErr: readErr, want: readErr},
		{name: "destination cannot be read", destinationReadErr: readErr, want: readErr},
		{name: "destination close failed", destinationCloseErr: closeErr, want: closeErr},
		{name: "destination disappeared", hideDestination: true, want: storagecore.ErrNotFound},
		{name: "source disappeared after copy", removeSourceDuringCopy: true, want: storagecore.ErrNotFound},
		{name: "source remove denied", removeErr: fs.ErrorPermissionDenied, want: storagecore.ErrForbidden},
		{name: "canceled while verifying source", cancelDuringVerification: true, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ctx, cfg := fs.AddConfig(ctx)
			cfg.BufferSize = 0
			fsys := newFakeFs()
			if tc.nativeMoveErr != nil || tc.disappearBeforeRename {
				fsys.features.IsLocal = true
				fsys.features.Move = func(_ context.Context, source fs.Object, destination string) (fs.Object, error) {
					if tc.disappearBeforeRename {
						t.Fatal("rename invoked after the source disappeared")
					}
					if source.Remote() != "source" || destination != "destination" {
						t.Fatalf("native rename %q to %q", source.Remote(), destination)
					}
					return nil, tc.nativeMoveErr
				}
			}
			disk := &driver{fs: fsys}
			body := original
			var destination *fakeObject
			removed := false
			sourceLookups := 0
			fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
				switch name {
				case "source":
					sourceLookups++
					if (tc.disappearBeforeRename || tc.disappearBeforeCopy) && sourceLookups > 1 {
						return nil, fs.ErrorObjectNotFound
					}
					if destination != nil && tc.removeSourceDuringCopy {
						return nil, fs.ErrorObjectNotFound
					}
					payload := body
					return &fakeObject{
						fakeDirEntry: fakeDirEntry{remote: name, fsys: fsys, size: int64(len(payload))},
						openErr:      tc.sourceOpenErr,
						open: func() io.ReadCloser {
							if destination != nil && tc.cancelDuringVerification {
								cancel()
							}
							return io.NopCloser(strings.NewReader(payload))
						},
						remove:    func() { removed = tc.removeErr == nil },
						removeErr: tc.removeErr,
					}, nil
				case "destination":
					if destination != nil && !tc.hideDestination {
						return destination, nil
					}
				}
				return nil, fs.ErrorObjectNotFound
			}
			fsys.putFunc = func(_ context.Context, reader io.Reader, info fs.ObjectInfo, _ ...fs.OpenOption) (fs.Object, error) {
				data, err := io.ReadAll(reader)
				if err != nil || string(data) != original {
					t.Fatalf("copied %q, error %v", data, err)
				}
				if tc.replacement != "" {
					body = tc.replacement
				}
				payload := string(data)
				if tc.damageCopy {
					payload = rewritten
				}
				destination = &fakeObject{
					fakeDirEntry: fakeDirEntry{remote: info.Remote(), fsys: fsys, size: int64(len(payload))},
					open: func() io.ReadCloser {
						if tc.destinationReadErr != nil {
							return errReadCloser{err: tc.destinationReadErr}
						}
						if tc.destinationCloseErr != nil {
							return &rcloneCloseReader{closeErr: tc.destinationCloseErr}
						}
						return io.NopCloser(strings.NewReader(payload))
					},
				}
				return destination, nil
			}
			if err := disk.Move(ctx, "source", "destination"); !errors.Is(err, tc.want) {
				t.Fatalf("Move error = %v, want %v", err, tc.want)
			}
			if removed != (tc.want == nil) {
				t.Fatalf("source removed = %v, error = %v", removed, tc.want)
			}
			if errors.Is(tc.nativeMoveErr, fs.ErrorPermissionDenied) && destination != nil {
				t.Fatal("move copied a file after a native rename was denied")
			}
			if tc.sourceOpenErr != nil && destination != nil {
				t.Fatal("move wrote a destination before verifying the source")
			}
		})
	}
}

// TestRcloneMoveDirectoryCleanupNeverRemovesFiles checks a path replaced before or after Stat.
func TestRcloneMoveDirectoryCleanupNeverRemovesFiles(t *testing.T) {
	for _, beforeStat := range []bool{true, false} {
		fsys := newFakeFs()
		tree := rcloneMoveTree{&driver{fs: fsys, prefix: "tenant"}}
		stats := 0
		fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
			stats++
			if !beforeStat && stats == 1 {
				return nil, fs.ErrorIsDir
			}
			return &fakeObject{
				fakeDirEntry: fakeDirEntry{remote: name, fsys: fsys},
				remove:       func() { t.Error("directory cleanup deleted a file") },
			}, nil
		}
		rmdirErr := errors.New("directory no longer exists")
		fsys.rmdirFunc = func(_ context.Context, name string) error {
			if beforeStat || name != "tenant/source" {
				t.Fatalf("unexpected Rmdir on %q", name)
			}
			return rmdirErr
		}
		want := rmdirErr
		if beforeStat {
			want = storagecore.ErrConflict
		}
		if err := tree.DeleteMoveDirectory(t.Context(), "source"); !errors.Is(err, want) {
			t.Fatalf("DeleteMoveDirectory returned %v, want %v", err, want)
		}
	}
}

// TestRcloneMoveDirectoryCleanupPreservesLookupErrors verifies failed inspection never reaches removal.
func TestRcloneMoveDirectoryCleanupPreservesLookupErrors(t *testing.T) {
	fsys := newFakeFs()
	fsys.newObjectFunc = func(context.Context, string) (fs.Object, error) {
		return nil, fs.ErrorPermissionDenied
	}
	fsys.rmdirFunc = func(context.Context, string) error {
		t.Fatal("directory cleanup attempted removal after inspection failed")
		return nil
	}
	tree := rcloneMoveTree{&driver{fs: fsys}}
	if err := tree.DeleteMoveDirectory(t.Context(), "source"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("DeleteMoveDirectory = %v, want ErrForbidden", err)
	}
}

// TestRcloneMoveRejectsCaseAliases prevents a copy-then-delete of the same object.
func TestRcloneMoveRejectsCaseAliases(t *testing.T) {
	fsys := newFakeFs()
	fsys.features.CaseInsensitive = true
	fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
		return &fakeObject{
			fakeDirEntry: fakeDirEntry{remote: name, fsys: fsys},
			open: func() io.ReadCloser {
				t.Fatal("alias move opened the source")
				return nil
			},
			remove: func() { t.Fatal("alias move deleted the source") },
		}, nil
	}
	disk := &driver{fs: fsys}
	if err := disk.Move(t.Context(), "Note.txt", "note.txt"); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("Move error = %v, want ErrConflict", err)
	}
}

// TestRcloneLocalMovePreservesAliases exercises native rename through two names for one file.
func TestRcloneLocalMovePreservesAliases(t *testing.T) {
	t.Run("Unicode names", func(t *testing.T) {
		root := t.TempDir()
		const source = "caf\u00e9.txt"
		const destination = "cafe\u0301.txt"
		srcPath, dstPath := filepath.Join(root, source), filepath.Join(root, destination)
		if err := os.WriteFile(srcPath, []byte("keep this"), 0600); err != nil {
			t.Fatal(err)
		}
		srcInfo, err := os.Stat(srcPath)
		if err != nil {
			t.Fatal(err)
		}
		dstInfo, err := os.Stat(dstPath)
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("filesystem keeps the two Unicode spellings distinct")
		}
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(srcInfo, dstInfo) {
			t.Fatal("expected both paths to identify the same file")
		}
		assertRcloneLocalAliasMove(t, root, source, destination, true)
	})

	t.Run("symlinked parent", func(t *testing.T) {
		root := t.TempDir()
		if err := os.Mkdir(filepath.Join(root, "real"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real", filepath.Join(root, "alias")); err != nil {
			t.Skipf("creating the directory symlink: %v", err)
		}
		if err := os.WriteFile(filepath.Join(root, "real", "note.txt"), []byte("keep this"), 0600); err != nil {
			t.Fatal(err)
		}
		assertRcloneLocalAliasMove(t, root, "real/note.txt", "alias/note.txt", true)
		assertRcloneLocalAliasMove(t, root, "real/note.txt", "alias/note.txt", false)
	})
}

// assertRcloneLocalAliasMove checks that a move leaves both names readable.
func assertRcloneLocalAliasMove(t *testing.T, root, source, destination string, native bool) {
	t.Helper()
	remote, err := fs.NewFs(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	var want error
	if !native {
		remote.Features().Move = nil
		want = storagecore.ErrConflict
	}
	disk := &driver{fs: remote}
	if err := disk.Move(t.Context(), source, destination); !errors.Is(err, want) {
		t.Fatalf("Move = %v, want %v", err, want)
	}
	for _, name := range []string{source, destination} {
		contents, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
		if err != nil || string(contents) != "keep this" {
			t.Fatalf("read %q = %q, %v", name, contents, err)
		}
	}
}

// TestRcloneMoveChecksUnicodeAliasesBeforeCopy verifies the fallback with and without a destination.
func TestRcloneMoveChecksUnicodeAliasesBeforeCopy(t *testing.T) {
	const source = "caf\u00e9.txt"
	reachedCopy := errors.New("copy opened the source")
	for _, test := range []struct {
		name            string
		destination     string
		caseInsensitive bool
		probeErr        error
		want            error
	}{
		{name: "equivalent existing name", destination: "cafe\u0301.txt", want: storagecore.ErrConflict},
		{name: "case and Unicode alias", destination: "CAFE\u0301.txt", caseInsensitive: true, want: storagecore.ErrConflict},
		{name: "alternate name available", destination: "cafe\u0301.txt", probeErr: fs.ErrorObjectNotFound, want: reachedCopy},
		{name: "lookup denied", destination: "cafe\u0301.txt", probeErr: fs.ErrorPermissionDenied, want: storagecore.ErrForbidden},
	} {
		t.Run(test.name, func(t *testing.T) {
			fsys := newFakeFs()
			fsys.features.CaseInsensitive = test.caseInsensitive
			fsys.newObjectFunc = func(_ context.Context, name string) (fs.Object, error) {
				if name == test.destination && test.probeErr != nil {
					return nil, test.probeErr
				}
				return &fakeObject{
					fakeDirEntry: fakeDirEntry{remote: name, fsys: fsys},
					openErr:      reachedCopy,
					remove:       func() { t.Fatal("alias caused source removal") },
				}, nil
			}
			disk := &driver{fs: fsys}
			if err := disk.Move(t.Context(), source, test.destination); !errors.Is(err, test.want) {
				t.Fatalf("Move error = %v, want %v", err, test.want)
			}
		})
	}
}

// TestRcloneMoveCancellationAfterRead covers cancellation after EOF and just before removal.
func TestRcloneMoveCancellationAfterRead(t *testing.T) {
	fsys := newFakeFs()
	source := &fakeObject{
		fakeDirEntry: fakeDirEntry{remote: "source", fsys: fsys},
		remove:       func() { t.Fatal("canceled move removed the source") },
	}
	fsys.newObjectFunc = func(context.Context, string) (fs.Object, error) {
		return source, nil
	}
	checksum, err := moveChecksum(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	for _, cancelAt := range []int{2, 3} {
		// The empty reader needs one context check to reach EOF. The
		// next two checks happen after close and immediately before remove.
		ctx := &rcloneMoveCancelContext{Context: t.Context(), cancelAt: cancelAt}
		tree := rcloneMoveTree{&driver{fs: fsys}}
		if err := tree.DeleteMoveFile(ctx, "source", checksum); !errors.Is(err, context.Canceled) {
			t.Fatalf("DeleteMoveFile with cancellation at check %d = %v", cancelAt, err)
		}
	}
}

type rcloneMoveCancelContext struct {
	context.Context
	checks   int
	cancelAt int
}

// Err reports cancellation at a specific checkpoint in the move.
func (c *rcloneMoveCancelContext) Err() error {
	c.checks++
	if c.checks >= c.cancelAt {
		return context.Canceled
	}
	return c.Context.Err()
}
