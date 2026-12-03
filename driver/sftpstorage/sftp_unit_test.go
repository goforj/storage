package sftpstorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/goforj/storage/storagecore"
	"golang.org/x/crypto/ssh"
)

// TestSFTPConstructorsAndAuth verifies required settings, secure host defaults, and dial cleanup.
func TestSFTPConstructorsAndAuth(t *testing.T) {
	if got := (Config{}).DriverName(); got != "sftp" {
		t.Fatalf("DriverName = %q", got)
	}

	t.Run("new missing host", func(t *testing.T) {
		_, err := New(context.Background(), Config{})
		if err == nil {
			t.Fatal("New returned nil error")
		}
	})

	t.Run("build auth missing credentials", func(t *testing.T) {
		_, err := buildAuth(storagecore.ResolvedConfig{})
		if err == nil {
			t.Fatal("buildAuth returned nil error")
		}
	})

	t.Run("build auth invalid key", func(t *testing.T) {
		keyPath := t.TempDir() + "/id_ed25519"
		if err := os.WriteFile(keyPath, []byte("invalid"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
		_, err := buildAuth(storagecore.ResolvedConfig{SFTPKeyPath: keyPath})
		if err == nil {
			t.Fatal("buildAuth returned nil error")
		}
	})

	t.Run("build host key callback defaults", func(t *testing.T) {
		cb, err := buildHostKeyCallback(storagecore.ResolvedConfig{})
		if err == nil || cb != nil {
			t.Fatalf("buildHostKeyCallback = %v, %v; want secure-default error", cb, err)
		}
	})

	t.Run("build auth password", func(t *testing.T) {
		methods, err := buildAuth(storagecore.ResolvedConfig{SFTPPassword: "secret"})
		if err != nil {
			t.Fatalf("buildAuth password: %v", err)
		}
		if len(methods) != 1 {
			t.Fatalf("buildAuth methods = %d", len(methods))
		}
	})

	t.Run("build host key callback invalid known hosts", func(t *testing.T) {
		_, err := buildHostKeyCallback(storagecore.ResolvedConfig{SFTPKnownHostsPath: t.TempDir() + "/missing"})
		if err == nil {
			t.Fatal("buildHostKeyCallback returned nil error")
		}
	})

	t.Run("new from disk success and failures", func(t *testing.T) {
		original := connectSFTP
		t.Cleanup(func() { connectSFTP = original })
		connectSFTP = func(_ context.Context, addr string, _ *ssh.ClientConfig) (sftpClient, error) {
			if addr == "bad:22" {
				return nil, errors.New("dial boom")
			}
			return &fakeSFTPClient{}, nil
		}

		store, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{
			SFTPHost:                  "good",
			SFTPPassword:              "secret",
			SFTPInsecureIgnoreHostKey: true,
			Prefix:                    "pre",
		})
		if err != nil || store == nil {
			t.Fatalf("newFromDiskConfig success err=%v store=%v", err, store)
		}

		if _, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{
			SFTPHost:                  "bad",
			SFTPPassword:              "secret",
			SFTPInsecureIgnoreHostKey: true,
		}); err == nil {
			t.Fatal("newFromDiskConfig dial returned nil error")
		}

		if _, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{
			SFTPHost:                  "good",
			SFTPPassword:              "secret",
			SFTPInsecureIgnoreHostKey: true,
			Prefix:                    "../bad",
		}); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("newFromDiskConfig invalid prefix error = %v", err)
		}
	})
}

// TestSFTPPrefixHelpers verifies normalized prefix joining and exact-component stripping.
func TestSFTPPrefixHelpers(t *testing.T) {
	d := &driver{prefix: "pre"}
	fp, err := d.fullPath("file.txt")
	if err != nil {
		t.Fatalf("fullPath err: %v", err)
	}
	if fp != "pre/file.txt" {
		t.Fatalf("fullPath got %q", fp)
	}
	if got := d.stripPrefix("pre/path/to"); got != "path/to" {
		t.Fatalf("stripPrefix got %q", got)
	}
}

// TestSFTPWrapError verifies filesystem absence and permission errors retain storage identities.
func TestSFTPWrapError(t *testing.T) {
	if err := wrapError(os.ErrNotExist); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound")
	}
	if err := wrapError(os.ErrPermission); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("expected ErrForbidden")
	}
	if err := wrapError(errors.New("other")); errors.Is(err, storagecore.ErrNotFound) || errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("wrapError should preserve unrelated errors")
	}
}

// TestSFTPContextCancellation verifies canceled calls stop before accessing the SFTP client.
func TestSFTPContextCancellation(t *testing.T) {
	d := &driver{prefix: "pre"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := d.Get(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v", err)
	}
	if err := d.Put(ctx, "file.txt", []byte("hello")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put error = %v", err)
	}
	if err := d.Delete(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Delete error = %v", err)
	}
	if _, err := d.Exists(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Exists error = %v", err)
	}
	if _, err := d.List(ctx, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("List error = %v", err)
	}
	if err := d.Walk(ctx, "", func(storagecore.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Walk error = %v", err)
	}
	if err := d.Copy(ctx, "file.txt", "copy.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Copy error = %v", err)
	}
	if err := d.Move(ctx, "file.txt", "moved.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Move error = %v", err)
	}
	if _, err := d.URL(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("URL error = %v", err)
	}
}

// TestSFTPResolvedConfigAndHelpers verifies configuration mapping and traversal rejection.
func TestSFTPResolvedConfigAndHelpers(t *testing.T) {
	cfg := Config{
		Host:                  "127.0.0.1",
		Port:                  2022,
		User:                  "demo",
		Password:              "secret",
		KeyPath:               "/tmp/key",
		KnownHostsPath:        "/tmp/known_hosts",
		InsecureIgnoreHostKey: true,
		Prefix:                "pre",
	}
	resolved := cfg.ResolvedConfig()
	if resolved.Driver != "sftp" || resolved.SFTPHost != "127.0.0.1" || resolved.Prefix != "pre" || !resolved.SFTPInsecureIgnoreHostKey {
		t.Fatalf("ResolvedConfig = %+v", resolved)
	}

	d := &driver{}
	if got := d.stripPrefix("plain/path"); got != "plain/path" {
		t.Fatalf("stripPrefix without prefix = %q", got)
	}
	if _, err := d.fullPath("../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("fullPath invalid error = %v", err)
	}
}

type fakeSFTPClient struct {
	openData      string
	openReader    io.ReadCloser
	openErr       error
	openFile      *fakeWriteCloser
	openFileErr   error
	openFilePath  string
	openFileFlags int
	mkdirErr      error
	removeErr     error
	removePaths   []string
	removeDirErr  error
	removeDirs    []string
	renameErr     error
	renameOld     string
	renameNew     string
	statInfo      os.FileInfo
	statErr       error
	readDir       []os.FileInfo
	readDirErr    error
	closeErr      error
	openHook      func()
	openFileHook  func()
	removeHook    func()
	statHook      func()
}

// TestSFTPInvalidPathsAndThinWrappers covers validation before any client
// request and the background-context adapters omitted by the shared contract.
func TestSFTPInvalidPathsAndThinWrappers(t *testing.T) {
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

// Open returns the configured download body, payload, or open failure.
func (f *fakeSFTPClient) Open(string) (io.ReadCloser, error) {
	if f.openHook != nil {
		f.openHook()
	}
	if f.openErr != nil {
		return nil, f.openErr
	}
	if f.openReader != nil {
		return f.openReader, nil
	}
	return io.NopCloser(bytes.NewBufferString(f.openData)), nil
}

// OpenFile records the temporary path and flags before returning a fake writer.
func (f *fakeSFTPClient) OpenFile(path string, flags int) (io.WriteCloser, error) {
	if f.openFileHook != nil {
		f.openFileHook()
	}
	f.openFilePath = path
	f.openFileFlags = flags
	if f.openFileErr != nil {
		return nil, f.openFileErr
	}
	if f.openFile == nil {
		f.openFile = &fakeWriteCloser{}
	}
	return f.openFile, nil
}

// MkdirAll returns the configured parent-creation failure.
func (f *fakeSFTPClient) MkdirAll(string) error {
	return f.mkdirErr
}

// Remove records file and temporary cleanup paths before returning its configured failure.
func (f *fakeSFTPClient) Remove(path string) error {
	f.removePaths = append(f.removePaths, path)
	if f.removeHook != nil {
		f.removeHook()
	}
	return f.removeErr
}

// RemoveDirectory supports non-recursive directory deletion in the test fixture.
func (f *fakeSFTPClient) RemoveDirectory(path string) error {
	f.removeDirs = append(f.removeDirs, path)
	return f.removeDirErr
}

// PosixRename records atomic replacement endpoints and returns its configured failure.
func (f *fakeSFTPClient) PosixRename(oldname, newname string) error {
	f.renameOld = oldname
	f.renameNew = newname
	return f.renameErr
}

// Stat returns configured remote metadata or lookup failure.
func (f *fakeSFTPClient) Stat(string) (os.FileInfo, error) {
	if f.statHook != nil {
		f.statHook()
	}
	return f.statInfo, f.statErr
}

// ReadDir returns configured immediate children or listing failure.
func (f *fakeSFTPClient) ReadDir(string) ([]os.FileInfo, error) {
	return f.readDir, f.readDirErr
}

// Close makes fake SFTP client cleanup succeed.
func (f *fakeSFTPClient) Close() error { return f.closeErr }

type fakeWriteCloser struct {
	buf        bytes.Buffer
	writeErr   error
	closeErr   error
	afterWrite func()
	zeroWrite  bool
}

// Write captures bytes and can cancel or fail an upload after the write boundary.
func (f *fakeWriteCloser) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	if f.zeroWrite {
		return 0, nil
	}
	n, err := f.buf.Write(p)
	if f.afterWrite != nil {
		f.afterWrite()
	}
	return n, err
}

// Close returns the configured temporary-writer cleanup failure.
func (f *fakeWriteCloser) Close() error { return f.closeErr }

type fakeFileInfo struct {
	name  string
	size  int64
	isDir bool
}

// Name returns the configured remote basename.
func (f fakeFileInfo) Name() string { return f.name }

// Size returns the configured remote byte length.
func (f fakeFileInfo) Size() int64 { return f.size }

// Mode marks configured fixture directories with os.ModeDir.
func (f fakeFileInfo) Mode() os.FileMode {
	if f.isDir {
		return os.ModeDir
	}
	return 0
}

// ModTime supplies a valid timestamp for os.FileInfo.
func (f fakeFileInfo) ModTime() time.Time { return time.Now() }

// IsDir returns the configured file-versus-directory distinction.
func (f fakeFileInfo) IsDir() bool { return f.isDir }

// Sys reports no platform-specific fixture metadata.
func (f fakeFileInfo) Sys() interface{} { return nil }

// TestSFTPFakeBackedOperations verifies core storage operations through the SFTP adapter boundary.
func TestSFTPFakeBackedOperations(t *testing.T) {
	client := &fakeSFTPClient{
		openData: "hello",
		statInfo: fakeFileInfo{name: "file.txt", size: 5},
		readDir: []os.FileInfo{
			fakeFileInfo{name: "file.txt", size: 5},
			fakeFileInfo{name: "folder", isDir: true},
		},
	}
	d := &driver{client: client, prefix: "pre"}

	data, err := d.Get(context.Background(), "file.txt")
	if err != nil || string(data) != "hello" {
		t.Fatalf("Get = %q err=%v", data, err)
	}
	if err := d.Put(context.Background(), "folder/file.txt", []byte("payload")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got := client.openFile.buf.String(); got != "payload" {
		t.Fatalf("written payload = %q", got)
	}
	if client.openFilePath == "pre/folder/file.txt" || client.renameNew != "pre/folder/file.txt" {
		t.Fatalf("Put temporary=%q rename=%q->%q", client.openFilePath, client.renameOld, client.renameNew)
	}
	if client.openFileFlags&os.O_EXCL == 0 || client.openFileFlags&os.O_TRUNC != 0 {
		t.Fatalf("Put flags = %d", client.openFileFlags)
	}
	if err := d.Delete(context.Background(), "file.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	entry, err := d.Stat(context.Background(), "file.txt")
	if err != nil || entry.Path != "file.txt" || entry.Size != 5 || entry.IsDir {
		t.Fatalf("Stat = %+v err=%v", entry, err)
	}
	exists, err := d.Exists(context.Background(), "file.txt")
	if err != nil || !exists {
		t.Fatalf("Exists = %v err=%v", exists, err)
	}
	entries, err := d.List(context.Background(), "")
	if err != nil || len(entries) != 2 {
		t.Fatalf("List = %+v err=%v", entries, err)
	}
}

// TestSFTPPutFailurePreservesDestination verifies failed or canceled uploads never replace live data.
func TestSFTPPutFailurePreservesDestination(t *testing.T) {
	t.Run("write failure removes temporary without rename", func(t *testing.T) {
		writeErr := errors.New("write boom")
		client := &fakeSFTPClient{openFile: &fakeWriteCloser{writeErr: writeErr}}
		d := &driver{client: client, prefix: "pre"}
		if err := d.Put(context.Background(), "file.txt", []byte("replacement")); !errors.Is(err, writeErr) {
			t.Fatalf("Put error = %v", err)
		}
		if client.renameNew != "" {
			t.Fatalf("Put renamed failed upload to %q", client.renameNew)
		}
		if len(client.removePaths) != 1 || client.removePaths[0] != client.openFilePath {
			t.Fatalf("removed paths = %v temporary=%q", client.removePaths, client.openFilePath)
		}
	})

	t.Run("rename failure cleans complete temporary", func(t *testing.T) {
		renameErr := errors.New("rename boom")
		client := &fakeSFTPClient{renameErr: renameErr}
		d := &driver{client: client, prefix: "pre"}
		if err := d.Put(context.Background(), "file.txt", []byte("replacement")); !errors.Is(err, renameErr) {
			t.Fatalf("Put error = %v", err)
		}
		if client.renameNew != "pre/file.txt" || len(client.removePaths) != 1 || client.removePaths[0] != client.openFilePath {
			t.Fatalf("rename=%q->%q removed=%v temporary=%q", client.renameOld, client.renameNew, client.removePaths, client.openFilePath)
		}
	})

	t.Run("cancellation after write aborts before rename", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		client := &fakeSFTPClient{openFile: &fakeWriteCloser{afterWrite: cancel}}
		d := &driver{client: client, prefix: "pre"}
		if err := d.Put(ctx, "file.txt", []byte("replacement")); !errors.Is(err, context.Canceled) {
			t.Fatalf("Put error = %v", err)
		}
		if client.renameNew != "" || len(client.removePaths) != 1 {
			t.Fatalf("rename target=%q removed=%v", client.renameNew, client.removePaths)
		}
	})
}

// TestSFTPRootAndSamePathMutations verifies root guards and source-validating no-op operations.
func TestSFTPRootAndSamePathMutations(t *testing.T) {
	for _, prefix := range []string{"", "pre"} {
		t.Run("prefix="+prefix, func(t *testing.T) {
			client := &fakeSFTPClient{
				openData: "payload",
				statInfo: fakeFileInfo{name: "file.txt", size: 7},
			}
			d := &driver{client: client, prefix: prefix}
			if err := d.Copy(context.Background(), "file.txt", "file.txt"); err != nil {
				t.Fatalf("Copy same path: %v", err)
			}
			if err := d.Move(context.Background(), "file.txt", "file.txt"); err != nil {
				t.Fatalf("Move same path: %v", err)
			}
			if client.renameNew != "" {
				t.Fatalf("same-path operations renamed to %q", client.renameNew)
			}
			client.statErr = os.ErrNotExist
			if err := d.Move(context.Background(), "missing", "missing"); !errors.Is(err, storagecore.ErrNotFound) {
				t.Fatalf("Move missing same path error = %v", err)
			}
			client.statErr = nil
			for name, err := range map[string]error{
				"put":         d.Put(context.Background(), "", []byte("root")),
				"copy source": d.Copy(context.Background(), "", "file.txt"),
				"copy target": d.Copy(context.Background(), "file.txt", ""),
				"move source": d.Move(context.Background(), "", "other"),
				"move target": d.Move(context.Background(), "file.txt", ""),
				"delete":      d.Delete(context.Background(), ""),
			} {
				if !errors.Is(err, storagecore.ErrForbidden) {
					t.Errorf("%s root error = %v", name, err)
				}
			}
		})
	}
}

// TestSFTPDeleteDispatchesByType verifies directories use the server's non-recursive operation.
func TestSFTPDeleteDispatchesByType(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		client := &fakeSFTPClient{statInfo: fakeFileInfo{name: "file.txt"}}
		d := &driver{client: client}
		if err := d.Delete(context.Background(), "file.txt"); err != nil {
			t.Fatalf("Delete file: %v", err)
		}
		if len(client.removePaths) != 1 || len(client.removeDirs) != 0 {
			t.Fatalf("file removal calls: files=%v dirs=%v", client.removePaths, client.removeDirs)
		}
	})

	t.Run("empty directory", func(t *testing.T) {
		client := &fakeSFTPClient{statInfo: fakeFileInfo{name: "folder", isDir: true}}
		d := &driver{client: client}
		if err := d.Delete(context.Background(), "folder"); err != nil {
			t.Fatalf("Delete directory: %v", err)
		}
		if len(client.removeDirs) != 1 || len(client.removePaths) != 0 {
			t.Fatalf("directory removal calls: files=%v dirs=%v", client.removePaths, client.removeDirs)
		}
	})

	t.Run("nonempty directory", func(t *testing.T) {
		client := &fakeSFTPClient{
			statInfo:     fakeFileInfo{name: "folder", isDir: true},
			removeDirErr: syscall.ENOTEMPTY,
		}
		d := &driver{client: client}
		if err := d.Delete(context.Background(), "folder"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Delete nonempty directory error = %v", err)
		}
	})
}

// TestSFTPLogicalRootIsSynthetic verifies prefixes never expose an exact backend object.
func TestSFTPLogicalRootIsSynthetic(t *testing.T) {
	tests := []struct {
		name   string
		client *fakeSFTPClient
		prefix string
	}{
		{name: "unprefixed empty root", client: &fakeSFTPClient{}, prefix: ""},
		{name: "missing prefix", client: &fakeSFTPClient{statErr: os.ErrNotExist, readDirErr: os.ErrNotExist}, prefix: "pre"},
		{name: "exact prefix object", client: &fakeSFTPClient{statInfo: fakeFileInfo{name: "pre"}, readDirErr: errors.New("not a directory")}, prefix: "pre"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := &driver{client: tt.client, prefix: tt.prefix}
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
		})
	}
}

// TestSFTPFakeWalkAndErrors verifies recursive callbacks, error mapping, and object-only existence.
func TestSFTPFakeWalkAndErrors(t *testing.T) {
	t.Run("walk file path", func(t *testing.T) {
		d := &driver{
			client: &fakeSFTPClient{statInfo: fakeFileInfo{name: "file.txt", size: 4}},
			prefix: "pre",
		}
		var got []storagecore.Entry
		if err := d.Walk(context.Background(), "file.txt", func(entry storagecore.Entry) error {
			got = append(got, entry)
			return nil
		}); err != nil {
			t.Fatalf("Walk: %v", err)
		}
		if len(got) != 1 || got[0].Path != "file.txt" {
			t.Fatalf("Walk entries = %+v", got)
		}
	})

	t.Run("walk recursive and callback error", func(t *testing.T) {
		client := &fakeSFTPClient{
			statInfo: fakeFileInfo{name: "folder", isDir: true},
			readDir: []os.FileInfo{
				fakeFileInfo{name: "file-a.txt", size: 1},
				fakeFileInfo{name: "sub", isDir: true},
			},
		}
		d := &driver{client: client, prefix: "pre"}
		stop := errors.New("stop")
		err := d.Walk(context.Background(), "folder", func(entry storagecore.Entry) error {
			if entry.Path == "folder/sub" {
				return stop
			}
			return nil
		})
		if !errors.Is(err, stop) {
			t.Fatalf("Walk callback error = %v", err)
		}
	})

	t.Run("operation errors", func(t *testing.T) {
		d := &driver{
			client: &fakeSFTPClient{
				openErr:     os.ErrNotExist,
				mkdirErr:    os.ErrPermission,
				removeErr:   os.ErrPermission,
				statErr:     os.ErrPermission,
				readDirErr:  os.ErrPermission,
				openFileErr: os.ErrPermission,
			},
			prefix: "pre",
		}
		if _, err := d.Get(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Get error = %v", err)
		}
		if err := d.Put(context.Background(), "file.txt", []byte("x")); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Put error = %v", err)
		}
		if err := d.Delete(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Delete error = %v", err)
		}
		if _, err := d.Stat(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Stat error = %v", err)
		}
		if _, err := d.Exists(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Exists error = %v", err)
		}
		if _, err := d.List(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("List error = %v", err)
		}
	})

	t.Run("exists false for dir and missing", func(t *testing.T) {
		d := &driver{client: &fakeSFTPClient{statInfo: fakeFileInfo{name: "dir", isDir: true}}, prefix: "pre"}
		ok, err := d.Exists(context.Background(), "dir")
		if err != nil || ok {
			t.Fatalf("Exists dir = %v err=%v", ok, err)
		}
		d = &driver{client: &fakeSFTPClient{statErr: os.ErrNotExist}, prefix: "pre"}
		ok, err = d.Exists(context.Background(), "missing")
		if err != nil || ok {
			t.Fatalf("Exists missing = %v err=%v", ok, err)
		}
	})

	t.Run("read and write body failures", func(t *testing.T) {
		d := &driver{
			client: &fakeSFTPClient{
				openReader: &failingReadCloser{},
				openFile:   &fakeWriteCloser{writeErr: errors.New("write boom")},
			},
			prefix: "pre",
		}
		if _, err := d.Get(context.Background(), "file.txt"); err == nil {
			t.Fatal("Get returned nil error")
		}
		if err := d.Put(context.Background(), "file.txt", []byte("x")); err == nil {
			t.Fatal("Put returned nil error")
		}
	})
}

// TestSFTPEdgeFailures covers pagination, transfer cleanup, relocation, and
// closed-client behavior that the shared contract cannot induce.
func TestSFTPEdgeFailures(t *testing.T) {
	t.Run("pagination and callback validation", func(t *testing.T) {
		client := &fakeSFTPClient{readDir: []os.FileInfo{
			fakeFileInfo{name: "a"}, fakeFileInfo{name: "b"},
		}}
		d := &driver{client: client}
		page, err := d.ListPage(context.Background(), "", 0, 1)
		if err != nil || len(page.Entries) != 1 || !page.HasMore {
			t.Fatalf("ListPage = %+v, %v", page, err)
		}
		if err := d.Walk(context.Background(), "", nil); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Walk nil callback error = %v", err)
		}
		if err := d.MakeDir(context.Background(), ""); err != nil {
			t.Fatalf("MakeDir root: %v", err)
		}
	})

	t.Run("copy and move failures", func(t *testing.T) {
		client := &fakeSFTPClient{openErr: os.ErrNotExist, statErr: os.ErrNotExist}
		d := &driver{client: client}
		if err := d.Copy(context.Background(), "missing", "copy"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Copy missing error = %v", err)
		}
		if err := d.Move(context.Background(), "missing", "moved"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Move missing error = %v", err)
		}

		client = &fakeSFTPClient{statInfo: fakeFileInfo{name: "file"}, renameErr: os.ErrPermission}
		d = &driver{client: client}
		if err := d.Move(context.Background(), "file", "moved"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Move rename error = %v", err)
		}
	})

	t.Run("temporary cleanup errors are joined", func(t *testing.T) {
		writeErr := errors.New("write")
		closeErr := errors.New("close")
		removeErr := errors.New("remove")
		client := &fakeSFTPClient{
			openFile:  &fakeWriteCloser{writeErr: writeErr, closeErr: closeErr},
			removeErr: removeErr,
		}
		d := &driver{client: client}
		err := d.Put(context.Background(), "file", []byte("data"))
		if !errors.Is(err, writeErr) || !errors.Is(err, closeErr) || !errors.Is(err, removeErr) {
			t.Fatalf("Put joined error = %v", err)
		}
	})

	t.Run("close is terminal", func(t *testing.T) {
		closeErr := errors.New("close")
		d := &driver{client: &fakeSFTPClient{closeErr: closeErr}}
		if err := d.Close(); !errors.Is(err, closeErr) {
			t.Fatalf("Close error = %v", err)
		}
		if err := d.Close(); !errors.Is(err, closeErr) {
			t.Fatalf("second Close error = %v", err)
		}
		calls := []func() error{
			func() error { _, err := d.Get(context.Background(), "file"); return err },
			func() error { return d.Put(context.Background(), "file", nil) },
			func() error { return d.MakeDir(context.Background(), "dir") },
			func() error { return d.Delete(context.Background(), "file") },
			func() error { _, err := d.Stat(context.Background(), "file"); return err },
			func() error { _, err := d.Exists(context.Background(), "file"); return err },
			func() error { _, err := d.List(context.Background(), ""); return err },
			func() error { return d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }) },
			func() error { return d.Copy(context.Background(), "file", "copy") },
			func() error { return d.Move(context.Background(), "file", "moved") },
		}
		for index, call := range calls {
			if err := call(); err == nil {
				t.Fatalf("closed call %d returned nil error", index)
			}
		}
	})
}

// TestSFTPPostClientCancellation verifies cancellation wins when it arrives
// across an SFTP call boundary that cannot accept a context directly.
func TestSFTPPostClientCancellation(t *testing.T) {
	tests := []struct {
		name string
		call func(*driver, context.Context) error
		make func(context.CancelFunc) *fakeSFTPClient
	}{
		{name: "get", call: func(d *driver, ctx context.Context) error { _, err := d.Get(ctx, "file"); return err }, make: func(cancel context.CancelFunc) *fakeSFTPClient {
			return &fakeSFTPClient{openData: "data", openHook: cancel}
		}},
		{name: "delete stat", call: func(d *driver, ctx context.Context) error { return d.Delete(ctx, "file") }, make: func(cancel context.CancelFunc) *fakeSFTPClient {
			return &fakeSFTPClient{statInfo: fakeFileInfo{name: "file"}, statHook: cancel}
		}},
		{name: "delete remove", call: func(d *driver, ctx context.Context) error { return d.Delete(ctx, "file") }, make: func(cancel context.CancelFunc) *fakeSFTPClient {
			return &fakeSFTPClient{statInfo: fakeFileInfo{name: "file"}, removeHook: cancel}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			d := &driver{client: test.make(cancel)}
			if err := test.call(d, ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// TestSFTPPureHelperEdges covers configuration validation, stream cleanup,
// and short writes without requiring an SSH server.
func TestSFTPPureHelperEdges(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := newFromDiskConfig(ctx, storagecore.ResolvedConfig{SFTPHost: "host"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("newFromDiskConfig canceled error = %v", err)
	}
	if _, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{
		SFTPHost: "host", SFTPPassword: "secret", SFTPKnownHostsPath: "known", SFTPInsecureIgnoreHostKey: true,
	}); err == nil {
		t.Fatal("newFromDiskConfig accepted conflicting host-key settings")
	}
	for _, port := range []int{-1, 65536} {
		if _, err := New(context.Background(), Config{Host: "host", Port: port, Password: "secret", InsecureIgnoreHostKey: true}); err == nil {
			t.Fatalf("New accepted port %d", port)
		}
	}
	if _, err := buildAuth(storagecore.ResolvedConfig{SFTPKeyPath: filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatal("buildAuth missing key returned nil error")
	}
	if _, err := buildHostKeyCallback(storagecore.ResolvedConfig{SFTPKnownHostsPath: "known", SFTPInsecureIgnoreHostKey: true}); err == nil {
		t.Fatal("buildHostKeyCallback accepted conflicting settings")
	}
	if _, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{SFTPHost: "host", SFTPInsecureIgnoreHostKey: true}); err == nil {
		t.Fatal("newFromDiskConfig missing auth returned nil error")
	}
	if _, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{SFTPHost: "host", SFTPPassword: "secret"}); err == nil {
		t.Fatal("newFromDiskConfig missing host verification returned nil error")
	}

	closeErr := errors.New("close")
	writeErr := errors.New("write")
	d := &driver{client: &fakeSFTPClient{openReader: &sftpTrackedReader{Reader: bytes.NewReader([]byte("data")), closeErr: closeErr}}}
	if _, err := d.Get(context.Background(), "file"); !errors.Is(err, closeErr) {
		t.Fatalf("Get close error = %v", err)
	}
	d = &driver{client: &fakeSFTPClient{openFile: &fakeWriteCloser{zeroWrite: true}}}
	if err := d.Put(context.Background(), "file", []byte("data")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("Put short write error = %v", err)
	}
	d = &driver{client: &fakeSFTPClient{mkdirErr: os.ErrPermission}}
	if err := d.MakeDir(context.Background(), "dir"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("MakeDir error = %v", err)
	}
	d = &driver{client: &fakeSFTPClient{openFileErr: os.ErrPermission}}
	if err := d.Put(context.Background(), "file", []byte("data")); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Put open error = %v", err)
	}
	d = &driver{client: &fakeSFTPClient{openFile: &fakeWriteCloser{closeErr: closeErr}}}
	if err := d.Put(context.Background(), "file", []byte("data")); !errors.Is(err, closeErr) {
		t.Fatalf("Put close error = %v", err)
	}
	d = &driver{client: &fakeSFTPClient{openFile: &fakeWriteCloser{writeErr: writeErr}, removeErr: os.ErrNotExist}}
	if err := d.Put(context.Background(), "file", []byte("data")); !errors.Is(err, writeErr) {
		t.Fatalf("Put cleanup not-found error = %v", err)
	}
	d = &driver{client: &fakeSFTPClient{statInfo: fakeFileInfo{name: "file"}, mkdirErr: os.ErrPermission}}
	if err := d.Move(context.Background(), "file", "nested/moved"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Move mkdir error = %v", err)
	}

	if _, err := copyContext(context.Background(), sftpFailingWriter{err: writeErr}, bytes.NewReader([]byte("x"))); !errors.Is(err, writeErr) {
		t.Fatalf("copyContext write error = %v", err)
	}
	if _, err := copyContext(context.Background(), sftpShortWriter{}, bytes.NewReader([]byte("x"))); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("copyContext short write error = %v", err)
	}
	if err := joinCleanup(nil, closeErr); !errors.Is(err, closeErr) {
		t.Fatalf("joinCleanup cleanup error = %v", err)
	}
	if err := (&realSFTPClient{}).Close(); err != nil {
		t.Fatalf("empty real client Close = %v", err)
	}
}

// TestSFTPMidIterationCancellation verifies listing and walking recheck the
// caller context between remote entries.
func TestSFTPMidIterationCancellation(t *testing.T) {
	client := &fakeSFTPClient{
		statInfo: fakeFileInfo{name: "dir", isDir: true},
		readDir:  []os.FileInfo{fakeFileInfo{name: "a"}, fakeFileInfo{name: "b"}},
	}
	d := &driver{client: client}
	if _, err := d.List(&sftpStepContext{Context: context.Background(), cancelAt: 2}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("List cancellation = %v", err)
	}
	if err := d.Walk(&sftpStepContext{Context: context.Background(), cancelAt: 3}, "dir", func(storagecore.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("Walk cancellation = %v", err)
	}
}

type sftpStepContext struct {
	context.Context
	calls    int
	cancelAt int
}

// Err begins returning context.Canceled at the configured observation count.
func (c *sftpStepContext) Err() error {
	c.calls++
	if c.calls >= c.cancelAt {
		return context.Canceled
	}
	return nil
}

type sftpTrackedReader struct {
	io.Reader
	closeErr error
	closes   int
}

// Close returns the configured download cleanup failure.
func (r *sftpTrackedReader) Close() error {
	r.closes++
	return r.closeErr
}

// TestSFTPPutCanceledBeforeFirstWrite ensures cancellation cleans up a newly opened temporary file.
func TestSFTPPutCanceledBeforeFirstWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &fakeSFTPClient{openFileHook: cancel, openFile: &fakeWriteCloser{}}
	disk := &driver{client: client}
	if err := disk.Put(ctx, "destination", []byte("payload")); !errors.Is(err, context.Canceled) {
		t.Fatalf("put = %v", err)
	}
	if client.openFile.buf.Len() != 0 || client.renameNew != "" || len(client.removePaths) != 1 || client.removePaths[0] != client.openFilePath {
		t.Fatalf("wrote %d bytes, renamed to %q, removed %v", client.openFile.buf.Len(), client.renameNew, client.removePaths)
	}
}

// TestSFTPCopyStreamsAndStages verifies copying opens its destination before reading the source.
func TestSFTPCopyStreamsAndStages(t *testing.T) {
	payload := []byte("source content")
	readErr := errors.New("source read failed")
	closeErr := errors.New("source close failed")
	mkdirErr := errors.New("destination parent failed")
	for _, test := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "source read failure", err: readErr},
		{name: "source close failure", err: closeErr},
		{name: "destination parent failure", err: mkdirErr},
		{name: "cancellation", err: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			data := bytes.NewReader(payload)
			reader := &sftpTrackedReader{Reader: data}
			client := &fakeSFTPClient{openReader: reader, openFile: &fakeWriteCloser{}}
			client.openFileHook = func() {
				if data.Len() != len(payload) || reader.closes != 0 {
					t.Fatalf("source consumed before upload: %d bytes left, %d closes", data.Len(), reader.closes)
				}
			}
			switch test.err {
			case readErr:
				reader.Reader = io.MultiReader(data, sftpReadFailure{readErr})
			case closeErr:
				reader.closeErr = closeErr
			case mkdirErr:
				client.mkdirErr = mkdirErr
			case context.Canceled:
				client.openFile.afterWrite = cancel
			}
			disk := &driver{client: client, prefix: "pre"}
			if err := disk.Copy(ctx, "source", "dir/destination"); !errors.Is(err, test.err) {
				t.Fatalf("copy = %v, want %v", err, test.err)
			}
			if reader.closes != 1 {
				t.Fatalf("source closed %d times", reader.closes)
			}
			if test.err == mkdirErr {
				if client.openFilePath != "" || client.renameNew != "" {
					t.Fatal("upload reached the destination after mkdir failed")
				}
				return
			}
			if !bytes.Equal(client.openFile.buf.Bytes(), payload) || client.openFilePath == "pre/dir/destination" {
				t.Fatalf("staged payload = %q at %q", client.openFile.buf.Bytes(), client.openFilePath)
			}
			if test.err == nil {
				if client.renameOld != client.openFilePath || client.renameNew != "pre/dir/destination" || len(client.removePaths) != 0 {
					t.Fatalf("rename = %q -> %q, removals = %v", client.renameOld, client.renameNew, client.removePaths)
				}
				return
			}
			if client.renameNew != "" || len(client.removePaths) != 1 || client.removePaths[0] != client.openFilePath {
				t.Fatalf("failed transfer published %q or left temporary files: %v", client.renameNew, client.removePaths)
			}
		})
	}
}

type sftpReadFailure struct{ err error }

// Read injects an error after the preceding reader has delivered its payload.
func (r sftpReadFailure) Read([]byte) (int, error) { return 0, r.err }

type sftpFailingWriter struct {
	err error
}

// Write injects a destination failure.
func (w sftpFailingWriter) Write([]byte) (int, error) { return 0, w.err }

type sftpShortWriter struct{}

// Write accepts no bytes without error to exercise short-write handling.
func (sftpShortWriter) Write([]byte) (int, error) { return 0, nil }

type failingReadCloser struct{}

// Read injects a deterministic failure after a download opens.
func (failingReadCloser) Read([]byte) (int, error) { return 0, errors.New("read boom") }

// Close makes cleanup of the failing test reader succeed.
func (failingReadCloser) Close() error { return nil }

// TestSFTPDirectoryReadsRejectAliases keeps nonportable remote filenames from mapping to siblings.
func TestSFTPDirectoryReadsRejectAliases(t *testing.T) {
	disk := &driver{client: &fakeSFTPClient{
		statInfo: fakeFileInfo{isDir: true},
		readDir: []os.FileInfo{
			fakeFileInfo{name: ".", isDir: true},
			fakeFileInfo{name: "..", isDir: true},
			fakeFileInfo{name: "report "},
		},
	}}
	if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("List = %v", err)
	}
	if err := disk.Walk(context.Background(), "", func(entry storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("Walk = %v", err)
	}
}
