package storage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"time"

	"goforj.dev/storage/storagecore"
)

// FS presents a disk as a read-only Go filesystem rooted at ".". The caller
// owns the disk and must keep ctx alive while using the filesystem. Open
// streams files when supported and otherwise reads the entire file with Get.
// Permissions are synthetic and modification times are unknown.
// @group Files
//
// Example: read matching reports with io/fs
//
//	ctx := context.Background()
//	disk, err := storage.Build(ctx, memorystorage.Config{})
//	if err != nil { return err }
//	defer disk.Close()
//	if err := disk.Put(ctx, "reports/june.csv", []byte("sales,42")); err != nil { return err }
//	files := storage.FS(ctx, disk)
//	matches, err := fs.Glob(files, "reports/*.csv")
//	if err != nil { return err }
//	fmt.Println(matches)
//	// [reports/june.csv]
//	data, err := fs.ReadFile(files, "reports/june.csv")
//	if err != nil { return err }
//	fmt.Println(string(data))
//	// sales,42
func FS(ctx context.Context, disk Storage) fs.FS {
	return diskFS{ctx: normalizeContext(ctx), disk: disk}
}

// diskFS binds the context that io/fs operations cannot take directly.
type diskFS struct {
	ctx  context.Context
	disk Storage
}

// fileInfo adapts the portable subset of storage metadata.
type fileInfo struct{ entry Entry }

// Name returns only the last path component.
func (i fileInfo) Name() string { return path.Base(i.entry.Path) }

// Size reports the driver's byte count.
func (i fileInfo) Size() int64 { return i.entry.Size }

// ModTime returns zero because Entry has no timestamp.
func (i fileInfo) ModTime() time.Time { return time.Time{} }

// IsDir distinguishes prefixes from files.
func (i fileInfo) IsDir() bool { return i.entry.IsDir }

// Sys leaves driver metadata private.
func (i fileInfo) Sys() any { return nil }

// Mode exposes read access and directory traversal.
func (i fileInfo) Mode() fs.FileMode {
	if i.IsDir() {
		return fs.ModeDir | 0555
	}
	return 0444
}

// fsError preserves the driver error while supporting standard filesystem checks.
func fsError(op, name string, err error) error {
	switch {
	case errors.Is(err, ErrNotFound):
		err = errors.Join(fs.ErrNotExist, err)
	case errors.Is(err, ErrForbidden):
		err = errors.Join(fs.ErrPermission, err)
	}
	return &fs.PathError{Op: op, Path: name, Err: err}
}

// info rejects paths that the storage backend would rewrite to another name.
func (d diskFS) info(op, name string) (fileInfo, error) {
	if !fs.ValidPath(name) || name != "." && storagecore.ValidateEntryPath(name) != nil {
		return fileInfo{}, fsError(op, name, fs.ErrInvalid)
	}
	if err := d.ctx.Err(); err != nil {
		return fileInfo{}, fsError(op, name, err)
	}
	if name == "." {
		return fileInfo{Entry{IsDir: true}}, nil
	}
	entry, err := d.disk.Stat(d.ctx, name)
	if err != nil {
		return fileInfo{}, fsError(op, name, err)
	}
	entry.Path = name
	return fileInfo{entry}, nil
}

// Stat avoids fetching content for metadata-only operations.
func (d diskFS) Stat(name string) (fs.FileInfo, error) {
	info, err := d.info("stat", name)
	if err != nil {
		return nil, err
	}
	return info, nil
}

// Open returns a file stream or a directory with an independent listing cursor.
func (d diskFS) Open(name string) (fs.File, error) {
	info, err := d.info("open", name)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return &diskDir{view: d, info: info}, nil
	}
	reader, err := ReadStream(d.ctx, d.disk, name)
	if errors.Is(err, ErrUnsupported) {
		var data []byte
		data, err = d.disk.Get(d.ctx, name)
		reader = io.NopCloser(bytes.NewReader(data))
	}
	if err != nil {
		return nil, fsError("open", name, err)
	}
	return &diskFile{ctx: d.ctx, reader: reader, info: info}, nil
}

// diskFile closes the individual reader independently of the disk.
type diskFile struct {
	ctx    context.Context
	reader io.ReadCloser
	info   fileInfo
}

// Read rejects reads after Close even for drivers with a no-op closer.
func (f *diskFile) Read(dst []byte) (int, error) {
	if f.reader == nil {
		return 0, fsError("read", f.info.entry.Path, fs.ErrClosed)
	}
	if err := f.ctx.Err(); err != nil {
		return 0, fsError("read", f.info.entry.Path, err)
	}
	n, err := f.reader.Read(dst)
	if err != nil && err != io.EOF {
		return n, fsError("read", f.info.entry.Path, err)
	}
	return n, err
}

// Close releases the underlying stream once.
func (f *diskFile) Close() error {
	if f.reader == nil {
		return fsError("close", f.info.entry.Path, fs.ErrClosed)
	}
	reader := f.reader
	f.reader = nil
	return reader.Close()
}

// Stat reuses metadata from Open.
func (f *diskFile) Stat() (fs.FileInfo, error) { return f.info, nil }

// diskDir lists a directory once, on the first ReadDir call.
type diskDir struct {
	view    diskFS
	info    fileInfo
	entries []fs.DirEntry
	closed  bool
}

// Stat returns the opened directory's metadata.
func (d *diskDir) Stat() (fs.FileInfo, error) { return d.info, nil }

// Close releases any remaining listing.
func (d *diskDir) Close() error {
	d.closed = true
	d.entries = nil
	return nil
}

// Read requires callers to use ReadDir for directories.
func (d *diskDir) Read([]byte) (int, error) {
	return 0, fsError("read", path.Clean(d.info.entry.Path), fs.ErrInvalid)
}

// ReadDir preserves the listing order and io/fs end-of-directory conventions.
func (d *diskDir) ReadDir(n int) ([]fs.DirEntry, error) {
	dir := d.info.entry.Path
	if d.closed {
		return nil, fsError("readdir", path.Clean(dir), fs.ErrClosed)
	}
	if err := d.view.ctx.Err(); err != nil {
		return nil, fsError("readdir", path.Clean(dir), err)
	}
	if d.entries == nil {
		entries, err := d.view.disk.List(d.view.ctx, dir)
		if err != nil {
			return nil, fsError("readdir", path.Clean(dir), err)
		}
		d.entries = make([]fs.DirEntry, len(entries))
		for i, entry := range entries {
			d.entries[i] = fs.FileInfoToDirEntry(fileInfo{entry})
		}
	}
	if n > 0 && len(d.entries) == 0 {
		return nil, io.EOF
	}
	if n <= 0 || n > len(d.entries) {
		n = len(d.entries)
	}
	batch := d.entries[:n:n]
	d.entries = d.entries[n:]
	return batch, nil
}
