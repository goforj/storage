package storage

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"
	"testing"
	"testing/fstest"
	"testing/iotest"
	"text/template"
)

// fixtureDisk exercises the fallback for a disk with no streaming interface.
type fixtureDisk struct {
	stubFS
	files fstest.MapFS
}

// Stat converts the test filesystem's metadata into portable entries.
func (d fixtureDisk) Stat(_ context.Context, name string) (Entry, error) {
	if name == "denied" {
		return Entry{}, ErrForbidden
	}
	info, err := fs.Stat(d.files, name)
	if err != nil {
		return Entry{}, ErrNotFound
	}
	return Entry{Path: name, IsDir: info.IsDir(), Size: info.Size()}, nil
}

// List translates the logical root and returns immediate children.
func (d fixtureDisk) List(ctx context.Context, dir string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	items, err := fs.ReadDir(d.files, path.Clean(dir))
	if err != nil {
		return nil, err
	}
	var entries []Entry
	for _, item := range items {
		entry, err := d.Stat(ctx, path.Join(dir, item.Name()))
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Get reads a complete object through the fallback path.
func (d fixtureDisk) Get(_ context.Context, name string) ([]byte, error) {
	return fs.ReadFile(d.files, name)
}

// TestFS checks the standard library contract, including partial directory reads.
func TestFS(t *testing.T) {
	disk := fixtureDisk{files: fstest.MapFS{
		"a.txt":     {Data: []byte("one")},
		"dir/b.txt": {Data: []byte("two")},
		"dir/c.txt": {Data: []byte("three")},
	}}
	files := FS(context.Background(), disk)
	if err := fstest.TestFS(files, "a.txt", "dir/b.txt", "dir/c.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := template.ParseFS(files, "dir/*.txt"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../a.txt", " dir/b.txt", "dir\\b.txt", "/a.txt", "a.txt ", "dir//b.txt"} {
		if _, err := files.Open(name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%q: %v", name, err)
		}
	}
	if _, err := files.Open("missing"); !errors.Is(err, fs.ErrNotExist) || !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := fs.Stat(files, "denied"); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	view := FS(ctx, disk)
	dir, err := view.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := view.Open("a.txt"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := dir.Read(nil); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal(err)
	}
	listing := dir.(fs.ReadDirFile)
	if _, err := listing.ReadDir(1); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := dir.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := listing.ReadDir(-1); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
}

// streamingDisk lets tests distinguish a stream failure from missing stream support.
type streamingDisk struct{ stubFS }

// ReadStream returns a marker payload or a driver failure.
func (streamingDisk) ReadStream(_ context.Context, name string) (io.ReadCloser, error) {
	if name == "broken" {
		return io.NopCloser(iotest.ErrReader(ErrForbidden)), nil
	}
	if name == "fail" {
		return nil, ErrForbidden
	}
	return io.NopCloser(strings.NewReader("stream")), nil
}

// TestFSStream ensures a real driver error never falls back to Get.
func TestFSStream(t *testing.T) {
	files := FS(context.Background(), streamingDisk{})
	if data, err := fs.ReadFile(files, "file"); err != nil || string(data) != "stream" {
		t.Fatal(string(data), err)
	}
	if _, err := files.Open("fail"); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
}

// TestFSFileClose checks that buffered files obey the same lifetime as streams.
func TestFSFileClose(t *testing.T) {
	files := FS(context.Background(), fixtureDisk{files: fstest.MapFS{"test": {Data: []byte("ok")}}})
	file, err := files.Open("test")
	if err != nil {
		t.Fatal(err)
	}
	info, err := file.Stat()
	if err != nil || info.Sys() != nil || info.Size() != 2 {
		t.Fatal(info, err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Read(make([]byte, 1)); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
	if err := file.Close(); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
}

// TestFSCanceledHandles checks cancellation after both handles have buffered data.
func TestFSCanceledHandles(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	files := FS(ctx, fixtureDisk{files: fstest.MapFS{"a": {Data: []byte("one")}, "b": {Data: []byte("two")}}})
	file, err := files.Open("a")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	dir, err := files.Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	listing := dir.(fs.ReadDirFile)
	if _, err := listing.ReadDir(1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := file.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Errorf("read after cancellation: %v", err)
	}
	if _, err := listing.ReadDir(1); !errors.Is(err, context.Canceled) {
		t.Errorf("listing after cancellation: %v", err)
	}
}

// TestFSDriverErrors checks error translation on reads and directory listings.
func TestFSDriverErrors(t *testing.T) {
	_, err := fs.ReadFile(FS(t.Context(), streamingDisk{}), "broken")
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) || pathErr.Path != "broken" || !errors.Is(err, fs.ErrPermission) || !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	files := FS(t.Context(), fixtureDisk{files: fstest.MapFS{"denied": {}}})
	if _, err := fs.ReadDir(files, "."); !errors.Is(err, fs.ErrPermission) {
		t.Fatal(err)
	}
}
