package gcsstorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	storageapi "google.golang.org/api/storage/v1"

	"github.com/goforj/storage/storagecore"
)

// TestGCSConstructors verifies bucket, prefix, and emulator URL validation.
func TestGCSConstructors(t *testing.T) {
	t.Run("new missing bucket", func(t *testing.T) {
		_, err := New(context.Background(), Config{})
		if err == nil {
			t.Fatal("New returned nil error")
		}
	})

	t.Run("url emulator unsupported", func(t *testing.T) {
		d := &driver{emulator: true}
		_, err := d.URL(context.Background(), "file.txt")
		if !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("URL error = %v", err)
		}
	})

	t.Run("new invalid prefix", func(t *testing.T) {
		_, err := New(context.Background(), Config{Bucket: "bucket", Prefix: "../bad"})
		if !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("New invalid prefix error = %v", err)
		}
	})
}

// TestGCSKeyAndPrefixHelpers verifies prefix joining and exact-component stripping.
func TestGCSKeyAndPrefixHelpers(t *testing.T) {
	d := &driver{prefix: "pre"}
	k, err := d.key("file.txt")
	if err != nil {
		t.Fatalf("key err: %v", err)
	}
	if k != "pre/file.txt" {
		t.Fatalf("key got %q", k)
	}
	if got := d.stripPrefix("pre/dir/file"); got != "dir/file" {
		t.Fatalf("stripPrefix got %q", got)
	}
}

// TestGCSWrapError verifies native and HTTP absence retain ErrNotFound identity.
func TestGCSWrapError(t *testing.T) {
	if err := wrapError(storage.ErrObjectNotExist); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if !isNotFound(&googleapi.Error{Code: 404}) {
		t.Fatal("isNotFound should detect googleapi 404")
	}
	if err := wrapError(errors.New("other")); errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("wrapError should preserve non-not-found errors")
	}
	if isNotFound(errors.New("other")) {
		t.Fatal("isNotFound should ignore other errors")
	}
}

// TestGCSContextCancellation verifies canceled calls stop before accessing a bucket.
func TestGCSContextCancellation(t *testing.T) {
	d := &driver{prefix: "pre", emulator: false}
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
	if _, err := d.URL(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("URL error = %v", err)
	}
}

// TestGCSHelpers verifies resolved settings, path validation, and implied parent generation.
func TestGCSHelpers(t *testing.T) {
	cfg := Config{Bucket: "bucket", CredentialsJSON: "{}", Endpoint: "http://127.0.0.1:4443", Prefix: "pre"}
	resolved := cfg.ResolvedConfig()
	if cfg.DriverName() != "gcs" || resolved.GCSBucket != "bucket" || resolved.Prefix != "pre" || resolved.GCSEndpoint == "" {
		t.Fatalf("ResolvedConfig = %+v", resolved)
	}

	d := &driver{}
	if got := d.stripPrefix("plain/path"); got != "plain/path" {
		t.Fatalf("stripPrefix without prefix = %q", got)
	}
	if _, err := d.key("../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("key invalid error = %v", err)
	}
	if got := recursiveParentDirs("a/b/c/file.txt"); len(got) != 3 || got[0] != "a" || got[2] != "a/b/c" {
		t.Fatalf("recursiveParentDirs = %v", got)
	}
	if dirs := recursiveParentDirs("file.txt"); dirs != nil {
		t.Fatalf("recursiveParentDirs file = %v", dirs)
	}
}

type fakeGCSClient struct {
	bucket *fakeGCSBucket
}

// TestGCSInvalidPathsAndThinWrappers covers validation before any SDK request
// and the background-context adapters omitted by the shared contract.
func TestGCSInvalidPathsAndThinWrappers(t *testing.T) {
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

// Bucket returns the fake bucket shared by driver tests.
func (f fakeGCSClient) Bucket(string) gcsBucketHandle { return f.bucket }

// ListObjectsPage rejects cursor calls in fixtures that exercise the buffered APIs.
func (f fakeGCSClient) ListObjectsPage(context.Context, string, string, string, int) (*storageapi.Objects, error) {
	return nil, storagecore.ErrUnsupported
}

// Close makes fake client cleanup succeed.
func (f fakeGCSClient) Close() error { return nil }

type fakeGCSBucket struct {
	copyGeneration   int64
	copySource       string
	copyDestination  string
	deleteGeneration int64
	generationError  error
	object           *fakeGCSObject
	objects          []*storage.ObjectAttrs
	objectsErr       error
	signedURL        string
	signedErr        error
	queryPrefix      string
	iteratorHook     func()
}

// Object returns the fake object shared by bucket operations.
func (f *fakeGCSBucket) Object(string) gcsObjectHandle { return f.object }

// CreateMarker records the marker writer result.
func (f *fakeGCSBucket) CreateMarker(ctx context.Context, _ string) error {
	return f.object.NewWriter(ctx, 0).Close()
}

// CopyGeneration captures the observed generation passed to the provider.
func (f *fakeGCSBucket) CopyGeneration(_ context.Context, src, dst string, generation int64) error {
	f.copyGeneration = generation
	f.copySource, f.copyDestination = src, dst
	return f.generationError
}

// DeleteGeneration captures the precondition instead of deleting by name alone.
func (f *fakeGCSBucket) DeleteGeneration(_ context.Context, _ string, generation int64) error {
	f.deleteGeneration = generation
	return f.generationError
}

// Objects filters fixture metadata by query prefix and records that prefix.
func (f *fakeGCSBucket) Objects(_ context.Context, q *storage.Query) gcsObjectIterator {
	items := f.objects
	if q != nil {
		f.queryPrefix = q.Prefix
		items = nil
		for _, item := range f.objects {
			name := item.Name
			if name == "" {
				name = item.Prefix
			}
			if strings.HasPrefix(name, q.Prefix) {
				items = append(items, item)
			}
		}
	}
	return &fakeGCSIterator{items: items, err: f.objectsErr, hook: f.iteratorHook}
}

// SignedURL returns the configured link or signing failure.
func (f *fakeGCSBucket) SignedURL(string, *storage.SignedURLOptions) (string, error) {
	return f.signedURL, f.signedErr
}

type fakeGCSObject struct {
	readData   string
	readErr    error
	readBody   io.ReadCloser
	writeErr   error
	writeHook  func()
	abortErr   error
	abortWith  error
	closeCalls int
	abortCalls int
	writeBuf   bytes.Buffer
	chunkSize  int
	deleteErr  error
	attrs      *storage.ObjectAttrs
	attrsErr   error
}

// NewReader opens the configured body, payload, or read failure.
func (f *fakeGCSObject) NewReader(context.Context) (io.ReadCloser, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	if f.readBody != nil {
		return f.readBody, nil
	}
	return io.NopCloser(bytes.NewBufferString(f.readData)), nil
}

// NewWriter returns a writer that records commit and abort behavior on its object.
func (f *fakeGCSObject) NewWriter(_ context.Context, chunkSize int) gcsWriter {
	f.chunkSize = chunkSize
	return &fakeGCSWriter{parent: f}
}

// Delete returns the configured object-removal failure.
func (f *fakeGCSObject) Delete(context.Context) error {
	return f.deleteErr
}

// Attrs returns configured object metadata or lookup failure.
func (f *fakeGCSObject) Attrs(context.Context) (*storage.ObjectAttrs, error) {
	if f.attrsErr != nil {
		return nil, f.attrsErr
	}
	return f.attrs, nil
}

type fakeGCSWriter struct {
	parent *fakeGCSObject
}

// Write captures uploaded bytes unless a configured transfer failure occurs.
func (w *fakeGCSWriter) Write(p []byte) (int, error) {
	if w.parent.writeHook != nil {
		w.parent.writeHook()
	}
	if w.parent.writeErr != nil {
		return 0, w.parent.writeErr
	}
	return w.parent.writeBuf.Write(p)
}

// Close records a committed writer close and returns its configured failure.
func (w *fakeGCSWriter) Close() error {
	w.parent.closeCalls++
	return w.parent.writeErr
}

// CloseWithError records the abort cause and returns any configured cleanup failure.
func (w *fakeGCSWriter) CloseWithError(err error) error {
	w.parent.abortCalls++
	w.parent.abortWith = err
	return w.parent.abortErr
}

type fakeGCSIterator struct {
	items []*storage.ObjectAttrs
	err   error
	idx   int
	hook  func()
}

// Next yields configured metadata in order before returning iterator.Done.
func (it *fakeGCSIterator) Next() (*storage.ObjectAttrs, error) {
	if it.hook != nil {
		it.hook()
	}
	if it.err != nil {
		return nil, it.err
	}
	if it.idx >= len(it.items) {
		return nil, iterator.Done
	}
	item := it.items[it.idx]
	it.idx++
	return item, nil
}

// TestGCSFakeBackedOperations verifies core storage operations through the GCS adapter boundary.
func TestGCSFakeBackedOperations(t *testing.T) {
	object := &fakeGCSObject{
		readData: "hello",
		attrs:    &storage.ObjectAttrs{Name: "pre/file.txt", Size: 5},
	}
	bucket := &fakeGCSBucket{
		object: object,
		objects: []*storage.ObjectAttrs{
			{Prefix: "pre/dir/"},
			{Name: "pre/dir/file.txt", Size: 5},
		},
		signedURL: "https://signed.example/file",
	}
	d := &driver{
		client: fakeGCSClient{bucket: bucket},
		bucket: "bucket",
		prefix: "pre",
	}

	data, err := d.Get(context.Background(), "file.txt")
	if err != nil || string(data) != "hello" {
		t.Fatalf("Get = %q err=%v", data, err)
	}
	if err := d.Put(context.Background(), "file.txt", []byte("payload")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if got := object.writeBuf.String(); got != "payload" {
		t.Fatalf("written payload = %q", got)
	}
	if err := d.Delete(context.Background(), "file.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	entry, err := d.Stat(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if entry.Path != "file.txt" || entry.Size != 5 {
		t.Fatalf("Stat entry = %+v", entry)
	}
	exists, err := d.Exists(context.Background(), "file.txt")
	if err != nil || !exists {
		t.Fatalf("Exists = %v err=%v", exists, err)
	}
	entries, err := d.List(context.Background(), "dir")
	if err != nil || len(entries) != 2 {
		t.Fatalf("List entries=%v err=%v", entries, err)
	}
	if bucket.queryPrefix != "pre/dir/" {
		t.Fatalf("List query prefix = %q", bucket.queryPrefix)
	}
	url, err := d.URL(context.Background(), "file.txt")
	if err != nil || url == "" {
		t.Fatalf("URL = %q err=%v", url, err)
	}
}

// TestGCSFakeWalkAndErrorBranches verifies traversal, root guards, same-path copy, and cleanup failures.
func TestGCSFakeWalkAndErrorBranches(t *testing.T) {
	t.Run("walk file path", func(t *testing.T) {
		object := &fakeGCSObject{attrs: &storage.ObjectAttrs{Name: "pre/file.txt", Size: 4}}
		bucket := &fakeGCSBucket{
			object:  object,
			objects: []*storage.ObjectAttrs{},
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}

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
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		bucket := &fakeGCSBucket{
			object: object,
			objects: []*storage.ObjectAttrs{
				{Name: "pre/folder/file-a.txt", Size: 1},
				{Name: "pre/folder/file-b.txt", Size: 2},
			},
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}

		stop := errors.New("stop")
		err := d.Walk(context.Background(), "folder", func(entry storagecore.Entry) error {
			if entry.Path == "folder/file-b.txt" {
				return stop
			}
			return nil
		})
		if !errors.Is(err, stop) {
			t.Fatalf("Walk callback error = %v", err)
		}
	})

	t.Run("walk omits requested ancestors", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		bucket := &fakeGCSBucket{object: object, objects: []*storage.ObjectAttrs{
			{Name: "pre/move-dir/source/file.txt", Size: 1},
		}}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}
		var paths []string
		if err := d.Walk(context.Background(), "move-dir/source", func(entry storagecore.Entry) error {
			paths = append(paths, entry.Path)
			return nil
		}); err != nil {
			t.Fatalf("Walk: %v", err)
		}
		if slices.Contains(paths, "move-dir") || slices.Contains(paths, "move-dir/source") {
			t.Fatalf("Walk returned its root or an ancestor: %v", paths)
		}
	})

	t.Run("get put delete stat exists list url errors", func(t *testing.T) {
		object := &fakeGCSObject{
			readErr:   storage.ErrObjectNotExist,
			writeErr:  errors.New("write boom"),
			deleteErr: errors.New("delete boom"),
			attrsErr:  errors.New("attrs boom"),
		}
		bucket := &fakeGCSBucket{
			object:     object,
			objectsErr: errors.New("list boom"),
			signedErr:  errors.New("sign boom"),
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}

		if _, err := d.Get(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Get error = %v", err)
		}
		if err := d.Put(context.Background(), "file.txt", []byte("x")); err == nil {
			t.Fatal("Put returned nil error")
		}
		if err := d.Delete(context.Background(), "file.txt"); err == nil {
			t.Fatal("Delete returned nil error")
		}
		if _, err := d.Stat(context.Background(), "file.txt"); err == nil {
			t.Fatal("Stat returned nil error")
		}
		if _, err := d.Exists(context.Background(), "file.txt"); err == nil {
			t.Fatal("Exists returned nil error")
		}
		if _, err := d.List(context.Background(), ""); err == nil {
			t.Fatal("List returned nil error")
		}
		if _, err := d.URL(context.Background(), "file.txt"); err == nil {
			t.Fatal("URL returned nil error")
		}
	})

	t.Run("read failure after open", func(t *testing.T) {
		object := &fakeGCSObject{readBody: io.NopCloser(errReader{})}
		d := &driver{
			client: fakeGCSClient{bucket: &fakeGCSBucket{object: object}},
			bucket: "bucket",
			prefix: "pre",
		}
		if _, err := d.Get(context.Background(), "file.txt"); err == nil {
			t.Fatal("Get returned nil error")
		}
	})

	t.Run("put aborts writer without committing after write failure", func(t *testing.T) {
		writeErr := errors.New("write boom")
		abortErr := errors.New("abort boom")
		object := &fakeGCSObject{writeErr: writeErr, abortErr: abortErr}
		d := &driver{
			client: fakeGCSClient{bucket: &fakeGCSBucket{object: object}},
			bucket: "bucket",
			prefix: "pre",
		}
		err := d.Put(context.Background(), "file.txt", []byte("payload"))
		if !errors.Is(err, writeErr) || !errors.Is(err, abortErr) {
			t.Fatalf("Put error = %v", err)
		}
		if object.abortCalls != 1 || object.closeCalls != 0 || !errors.Is(object.abortWith, writeErr) {
			t.Fatalf("writer abortCalls=%d closeCalls=%d abortWith=%v", object.abortCalls, object.closeCalls, object.abortWith)
		}
	})

	t.Run("logical root mutations are rejected", func(t *testing.T) {
		object := &fakeGCSObject{attrs: &storage.ObjectAttrs{Name: "pre"}}
		bucket := &fakeGCSBucket{object: object}
		d := &driver{
			client: fakeGCSClient{bucket: bucket},
			bucket: "bucket",
			prefix: "pre",
		}
		if err := d.MakeDir(context.Background(), ""); err != nil {
			t.Fatalf("MakeDir root: %v", err)
		}
		entry, err := d.Stat(context.Background(), "")
		if err != nil || !entry.IsDir || entry.Path != "" {
			t.Fatalf("Stat root = %+v err=%v", entry, err)
		}
		if err := d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); err != nil {
			t.Fatalf("Walk empty root: %v", err)
		}
		if err := d.Put(context.Background(), "", []byte("payload")); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Put root error = %v", err)
		}
		if err := d.Delete(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Delete root error = %v", err)
		}
		if _, err := d.Get(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Get root error = %v", err)
		}
		if _, err := d.URL(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("URL root error = %v", err)
		}
		if err := d.Copy(context.Background(), "", "copy.txt"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Copy source root error = %v", err)
		}
		if err := d.Copy(context.Background(), "file.txt", ""); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Copy target root error = %v", err)
		}
		if object.closeCalls != 0 {
			t.Fatalf("logical root Put committed %d writers", object.closeCalls)
		}
		if err := d.Move(context.Background(), "file.txt", "file.txt"); err != nil {
			t.Fatalf("Move same path: %v", err)
		}
	})

	t.Run("walk root confines configured prefix", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		bucket := &fakeGCSBucket{
			object: object,
			objects: []*storage.ObjectAttrs{
				{Name: "assets/file.txt", Size: 1},
				{Name: "assets2/leak.txt", Size: 1},
			},
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "assets"}
		var paths []string
		if err := d.Walk(context.Background(), "", func(entry storagecore.Entry) error {
			paths = append(paths, entry.Path)
			return nil
		}); err != nil {
			t.Fatalf("Walk root: %v", err)
		}
		if bucket.queryPrefix != "assets/" {
			t.Fatalf("Walk query prefix = %q", bucket.queryPrefix)
		}
		if len(paths) != 1 || paths[0] != "file.txt" {
			t.Fatalf("Walk paths = %v", paths)
		}
	})

	t.Run("same-path copy validates without writing", func(t *testing.T) {
		object := &fakeGCSObject{readData: "payload"}
		d := &driver{client: fakeGCSClient{bucket: &fakeGCSBucket{object: object}}, bucket: "bucket"}
		if err := d.Copy(context.Background(), "file.txt", "file.txt"); err != nil {
			t.Fatalf("Copy same path: %v", err)
		}
		if object.closeCalls != 0 {
			t.Fatalf("same-path Copy committed %d writers", object.closeCalls)
		}
		object.attrsErr = storage.ErrObjectNotExist
		if err := d.Copy(context.Background(), "missing.txt", "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Copy missing same path error = %v", err)
		}
	})
}

// TestGCSDirectoryAndLifecycleEdges covers virtual-directory decisions and the
// terminal client lifecycle without requiring network credentials.
func TestGCSDirectoryAndLifecycleEdges(t *testing.T) {
	t.Run("explicit empty directory", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		bucket := &fakeGCSBucket{
			object:  object,
			objects: []*storage.ObjectAttrs{{Name: "pre/empty/", Generation: 1}},
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}

		entry, err := d.Stat(context.Background(), "empty")
		if err != nil || !entry.IsDir {
			t.Fatalf("Stat directory = %+v, %v", entry, err)
		}
		if err := d.Delete(context.Background(), "empty"); err != nil {
			t.Fatalf("Delete empty directory: %v", err)
		}
	})

	t.Run("non-empty directory", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		bucket := &fakeGCSBucket{
			object: object,
			objects: []*storage.ObjectAttrs{
				{Name: "pre/folder/", Generation: 1},
				{Name: "pre/folder/file.txt", Size: 1},
			},
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}
		if err := d.Delete(context.Background(), "folder"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Delete non-empty directory error = %v", err)
		}
	})

	t.Run("implicit and missing directories", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		bucket := &fakeGCSBucket{object: object, objects: []*storage.ObjectAttrs{{Name: "pre/implicit/file.txt"}}}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}
		entry, err := d.Stat(context.Background(), "implicit")
		if err != nil || !entry.IsDir {
			t.Fatalf("Stat implicit directory = %+v, %v", entry, err)
		}
		bucket.objects = nil
		if _, err := d.Stat(context.Background(), "missing"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Stat missing error = %v", err)
		}
		if exists, err := d.Exists(context.Background(), ""); err != nil || exists {
			t.Fatalf("Exists root = %v, %v", exists, err)
		}
		if exists, err := d.Exists(context.Background(), "missing"); err != nil || exists {
			t.Fatalf("Exists missing = %v, %v", exists, err)
		}
	})

	t.Run("listing filters markers and logical root", func(t *testing.T) {
		object := &fakeGCSObject{}
		bucket := &fakeGCSBucket{object: object, objects: []*storage.ObjectAttrs{
			{Name: "pre/"},
			{Name: "pre/file.txt", Size: 2},
			{Prefix: "pre/dir/"},
		}}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}
		page, err := d.ListPage(context.Background(), "", 0, 1)
		if err != nil || len(page.Entries) != 1 || !page.HasMore {
			t.Fatalf("ListPage = %+v, %v", page, err)
		}
		if err := d.Walk(context.Background(), "", nil); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Walk nil callback error = %v", err)
		}
		object.attrsErr = storage.ErrObjectNotExist
		bucket.objects = nil
		if err := d.Walk(context.Background(), "missing", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Walk missing error = %v", err)
		}
	})

	t.Run("close is terminal", func(t *testing.T) {
		bucket := &fakeGCSBucket{object: &fakeGCSObject{}}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket"}
		if err := d.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		if err := d.Close(); err != nil {
			t.Fatalf("second Close: %v", err)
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
			func() error { _, err := d.URL(context.Background(), "file"); return err },
		}
		for index, call := range calls {
			if err := call(); err == nil {
				t.Fatalf("closed call %d returned nil error", index)
			}
		}
	})
}

// TestGCSPureHelperEdges verifies endpoint validation, portable error mapping,
// and transfer failures independently of the cloud client.
func TestGCSPureHelperEdges(t *testing.T) {
	for _, endpoint := range []string{"relative", "ftp://host", "http://user@host", "http://host?query=1", "http://host#fragment"} {
		if _, err := normalizeEndpoint(endpoint); err == nil {
			t.Fatalf("normalizeEndpoint(%q) returned nil error", endpoint)
		}
	}
	if endpoint, err := normalizeEndpoint("http://localhost"); err != nil || endpoint != "http://localhost/storage/v1/" {
		t.Fatalf("normalizeEndpoint default = %q, %v", endpoint, err)
	}
	if endpoint, err := normalizeEndpoint("https://localhost/custom/"); err != nil || endpoint != "https://localhost/custom/" {
		t.Fatalf("normalizeEndpoint custom = %q, %v", endpoint, err)
	}
	if err := wrapError(nil); err != nil {
		t.Fatalf("wrapError nil = %v", err)
	}
	for _, code := range []int{401, 403} {
		if err := wrapError(&googleapi.Error{Code: code}); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("wrapError status %d = %v", code, err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := copyContext(ctx, io.Discard, strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("copyContext cancellation error = %v", err)
	}
	writeErr := errors.New("write")
	if _, err := copyContext(context.Background(), gcsFailingWriter{err: writeErr}, strings.NewReader("x")); !errors.Is(err, writeErr) {
		t.Fatalf("copyContext write error = %v", err)
	}
	if _, err := copyContext(context.Background(), gcsShortWriter{}, strings.NewReader("x")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("copyContext short write error = %v", err)
	}
	primary := errors.New("primary")
	cleanup := errors.New("cleanup")
	if err := joinCleanup(primary, cleanup); !errors.Is(err, primary) || !errors.Is(err, cleanup) {
		t.Fatalf("joinCleanup error = %v", err)
	}
	if err := joinCleanup(nil, cleanup); !errors.Is(err, cleanup) {
		t.Fatalf("joinCleanup cleanup = %v", err)
	}
}

// TestGCSListingCancellationAndFilters covers cancellation between iterator
// results and namespace-marker suppression in list and walk operations.
func TestGCSListingCancellationAndFilters(t *testing.T) {
	t.Run("list cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		bucket := &fakeGCSBucket{
			object:       &fakeGCSObject{},
			objects:      []*storage.ObjectAttrs{{Name: "pre/file"}},
			iteratorHook: cancel,
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}
		if _, err := d.List(ctx, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("List cancellation = %v", err)
		}
	})
	t.Run("walk cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		bucket := &fakeGCSBucket{
			object:       &fakeGCSObject{},
			objects:      []*storage.ObjectAttrs{{Name: "file"}},
			iteratorHook: cancel,
		}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket"}
		if err := d.Walk(ctx, "", func(storagecore.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("Walk cancellation = %v", err)
		}
	})
	t.Run("markers are filtered", func(t *testing.T) {
		bucket := &fakeGCSBucket{object: &fakeGCSObject{}, objects: []*storage.ObjectAttrs{
			{Prefix: "pre/"},
			{Name: "pre/"},
			{Name: "pre"},
		}}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket", prefix: "pre"}
		entries, err := d.List(context.Background(), "")
		if err != nil || len(entries) != 0 {
			t.Fatalf("List marker entries = %+v, %v", entries, err)
		}
	})
	t.Run("walk callback cancellation", func(t *testing.T) {
		bucket := &fakeGCSBucket{object: &fakeGCSObject{}, objects: []*storage.ObjectAttrs{{Name: "a"}, {Name: "b"}}}
		d := &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket"}
		ctx, cancel := context.WithCancel(context.Background())
		seen := 0
		err := d.Walk(ctx, "", func(storagecore.Entry) error {
			seen++
			cancel()
			return nil
		})
		if !errors.Is(err, context.Canceled) || seen != 1 {
			t.Fatalf("Walk callback cancellation = %v after %d entries", err, seen)
		}
	})
}

// TestGCSBackendFailureEdges verifies cleanup, mutation, and iterator failures
// remain observable instead of being mistaken for missing cloud objects.
func TestGCSBackendFailureEdges(t *testing.T) {
	t.Run("constructor failures", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := newFromDiskConfig(ctx, storagecore.ResolvedConfig{GCSBucket: "bucket"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("newFromDiskConfig cancellation = %v", err)
		}
		if _, err := newClient(ctx, storagecore.ResolvedConfig{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("newClient cancellation = %v", err)
		}
		if _, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{GCSBucket: "bucket", GCSEndpoint: "relative"}); err == nil {
			t.Fatal("newFromDiskConfig invalid endpoint returned nil error")
		}
		if _, err := newClient(context.Background(), storagecore.ResolvedConfig{GCSCredentialsJSON: "{"}); err == nil {
			t.Fatal("newClient invalid credentials returned nil error")
		}
	})

	t.Run("reader close failure", func(t *testing.T) {
		closeErr := errors.New("close")
		object := &fakeGCSObject{readBody: &gcsCloseReader{Reader: strings.NewReader("data"), err: closeErr}}
		d := newFakeGCSDriver(object, nil)
		if _, err := d.Get(context.Background(), "file"); !errors.Is(err, closeErr) {
			t.Fatalf("Get close error = %v", err)
		}
	})

	t.Run("post-read cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		object := &fakeGCSObject{readBody: &gcsCancelEOFReader{cancel: cancel}}
		d := newFakeGCSDriver(object, nil)
		if _, err := d.Get(ctx, "file"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Get cancellation = %v", err)
		}
	})

	t.Run("post-write cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		object := &fakeGCSObject{writeHook: cancel}
		d := newFakeGCSDriver(object, nil)
		if err := d.Put(ctx, "file", []byte("data")); !errors.Is(err, context.Canceled) || object.abortCalls != 1 {
			t.Fatalf("Put cancellation = %v aborts=%d", err, object.abortCalls)
		}
	})

	t.Run("post-copy cancellation and close failure", func(t *testing.T) {
		object := &fakeGCSObject{}
		d := newFakeGCSDriver(object, nil)
		ctx := &gcsStepContext{Context: context.Background(), cancelAt: 3}
		if err := d.Put(ctx, "file", nil); !errors.Is(err, context.Canceled) || object.abortCalls != 1 {
			t.Fatalf("Put post-copy cancellation = %v aborts=%d", err, object.abortCalls)
		}

		closeErr := errors.New("close")
		object = &fakeGCSObject{writeErr: closeErr}
		d = newFakeGCSDriver(object, nil)
		if err := d.Put(context.Background(), "file", nil); !errors.Is(err, closeErr) {
			t.Fatalf("Put close error = %v", err)
		}
	})

	t.Run("writer and delete failures", func(t *testing.T) {
		writeErr := errors.New("write close")
		object := &fakeGCSObject{writeErr: writeErr}
		d := newFakeGCSDriver(object, nil)
		if err := d.MakeDir(context.Background(), "dir"); !errors.Is(err, writeErr) {
			t.Fatalf("MakeDir close error = %v", err)
		}

		deleteErr := errors.New("delete")
		object = &fakeGCSObject{attrs: &storage.ObjectAttrs{}, deleteErr: deleteErr}
		d = newFakeGCSDriver(object, nil)
		if err := d.Delete(context.Background(), "file"); !errors.Is(err, deleteErr) {
			t.Fatalf("Delete object error = %v", err)
		}
	})

	t.Run("directory iterator failure", func(t *testing.T) {
		iterErr := errors.New("iterate")
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		d := newFakeGCSDriver(object, nil)
		d.client.(fakeGCSClient).bucket.objectsErr = iterErr
		if err := d.Delete(context.Background(), "dir"); !errors.Is(err, iterErr) {
			t.Fatalf("Delete iterator error = %v", err)
		}
	})

	t.Run("metadata and walk failures", func(t *testing.T) {
		backendErr := errors.New("backend")
		object := &fakeGCSObject{attrsErr: backendErr}
		d := newFakeGCSDriver(object, nil)
		if _, err := d.Stat(context.Background(), "file"); !errors.Is(err, backendErr) {
			t.Fatalf("Stat metadata error = %v", err)
		}
		if err := d.Walk(context.Background(), "file", func(storagecore.Entry) error { return nil }); !errors.Is(err, backendErr) {
			t.Fatalf("Walk metadata error = %v", err)
		}

		object.attrsErr = storage.ErrObjectNotExist
		d.client.(fakeGCSClient).bucket.objectsErr = backendErr
		if _, err := d.Stat(context.Background(), "file"); !errors.Is(err, backendErr) {
			t.Fatalf("Stat iterator error = %v", err)
		}
		if err := d.Walk(context.Background(), "file", func(storagecore.Entry) error { return nil }); !errors.Is(err, backendErr) {
			t.Fatalf("Walk iterator error = %v", err)
		}
	})

	t.Run("empty walk records", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		d := newFakeGCSDriver(object, []*storage.ObjectAttrs{{Name: ""}})
		if err := d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); err != nil {
			t.Fatalf("Walk empty records: %v", err)
		}
	})

	t.Run("empty list records and move failures", func(t *testing.T) {
		object := &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}
		d := newFakeGCSDriver(object, []*storage.ObjectAttrs{{Name: ""}})
		if entries, err := d.List(context.Background(), ""); err != nil || len(entries) != 0 {
			t.Fatalf("List empty record = %+v, %v", entries, err)
		}
		if err := d.Move(context.Background(), "", "destination"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Move root error = %v", err)
		}
		if err := d.Move(context.Background(), "missing", "destination"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Move missing source error = %v", err)
		}

		copyErr := errors.New("copy")
		object = &fakeGCSObject{attrs: &storage.ObjectAttrs{Generation: 1}}
		d = newFakeGCSDriver(object, nil)
		bucket := d.client.Bucket(d.bucket).(*fakeGCSBucket)
		bucket.generationError = copyErr
		if err := d.Move(context.Background(), "source", "destination"); !errors.Is(err, copyErr) {
			t.Fatalf("Move copy error = %v", err)
		}
	})
}

// newFakeGCSDriver constructs the minimal in-memory SDK boundary shared by
// backend edge tests.
func newFakeGCSDriver(object *fakeGCSObject, objects []*storage.ObjectAttrs) *driver {
	bucket := &fakeGCSBucket{object: object, objects: objects}
	return &driver{client: fakeGCSClient{bucket: bucket}, bucket: "bucket"}
}

type gcsCloseReader struct {
	io.Reader
	err error
}

// Close returns the configured cleanup failure.
func (r *gcsCloseReader) Close() error { return r.err }

type gcsCancelEOFReader struct {
	cancel context.CancelFunc
	done   bool
}

// Read cancels while completing the final chunk so GetContext observes the
// post-transfer context check.
func (r *gcsCancelEOFReader) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	p[0] = 'x'
	r.cancel()
	return 1, io.EOF
}

// Close completes reader cleanup successfully.
func (*gcsCancelEOFReader) Close() error { return nil }

type gcsStepContext struct {
	context.Context
	calls    int
	cancelAt int
}

// Err begins returning context.Canceled at the configured observation count.
func (c *gcsStepContext) Err() error {
	c.calls++
	if c.calls >= c.cancelAt {
		return context.Canceled
	}
	return nil
}

type gcsFailingWriter struct {
	err error
}

// Write injects the configured transfer failure.
func (w gcsFailingWriter) Write([]byte) (int, error) { return 0, w.err }

type gcsShortWriter struct{}

// Write accepts no bytes without an error to exercise short-write handling.
func (gcsShortWriter) Write([]byte) (int, error) { return 0, nil }

type errReader struct{}

// Read injects a deterministic transfer failure after a reader opens successfully.
func (errReader) Read([]byte) (int, error) { return 0, errors.New("read boom") }

// TestGCSCopyUsesProviderRewrite verifies copying needs neither a download nor a local upload.
func TestGCSCopyUsesProviderRewrite(t *testing.T) {
	object := &fakeGCSObject{readErr: errors.New("unexpected download")}
	disk := newFakeGCSDriver(object, nil)
	disk.prefix = "pre"
	bucket := disk.client.Bucket(disk.bucket).(*fakeGCSBucket)
	if err := disk.Copy(context.Background(), "source", "nested/destination"); err != nil {
		t.Fatal(err)
	}
	if bucket.copySource != "pre/source" || bucket.copyDestination != "pre/nested/destination" || bucket.copyGeneration != 0 || object.closeCalls != 0 {
		t.Fatalf("copy = %q -> %q, generation %d, writer commits %d", bucket.copySource, bucket.copyDestination, bucket.copyGeneration, object.closeCalls)
	}
	bucket.generationError = &googleapi.Error{Code: 404}
	if err := disk.Copy(context.Background(), "missing", "destination"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("copy missing source = %v", err)
	}
}

// TestGCSMovePinsSourceGeneration verifies both operations target the observed source generation.
func TestGCSMovePinsSourceGeneration(t *testing.T) {
	disk := newFakeGCSDriver(&fakeGCSObject{attrs: &storage.ObjectAttrs{Generation: 42}}, nil)
	bucket := disk.client.Bucket(disk.bucket).(*fakeGCSBucket)
	if err := disk.Move(context.Background(), "source", "destination"); err != nil {
		t.Fatal(err)
	}
	if bucket.copyGeneration != 42 || bucket.deleteGeneration != 42 {
		t.Fatalf("copy generation = %d, delete generation = %d", bucket.copyGeneration, bucket.deleteGeneration)
	}
	bucket.generationError = &googleapi.Error{Code: 412}
	if err := disk.DeleteMoveFile(context.Background(), "source", "42"); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("delete with stale generation = %v", err)
	}
	if err := disk.DeleteMoveFile(context.Background(), "source", "bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("delete with invalid generation = %v", err)
	}
}

// TestGCSListingRejectsAliases ensures logical paths cannot silently select different objects.
func TestGCSListingRejectsAliases(t *testing.T) {
	for _, attrs := range []*storage.ObjectAttrs{{Name: "report "}, {Prefix: "folder /"}} {
		disk := newFakeGCSDriver(nil, []*storage.ObjectAttrs{attrs})
		if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("List %+v = %v", attrs, err)
		}
	}
	disk := newFakeGCSDriver(nil, []*storage.ObjectAttrs{{Name: "folder//item"}})
	if err := disk.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("Walk = %v", err)
	}
}

// TestGCSMoveGuardsValidateInputs verifies the provider never sees an invalid move precondition.
func TestGCSMoveGuardsValidateInputs(t *testing.T) {
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	disk := newFakeGCSDriver(&fakeGCSObject{attrs: &storage.ObjectAttrs{}}, nil)
	for _, test := range []struct {
		name string
		want error
		call func() error
	}{
		{"copy canceled", context.Canceled, func() error { _, err := disk.CopyMoveFile(canceled, "source", "dst"); return err }},
		{"copy invalid source", storagecore.ErrForbidden, func() error { _, err := disk.CopyMoveFile(ctx, "../source", "dst"); return err }},
		{"copy invalid target", storagecore.ErrForbidden, func() error { _, err := disk.CopyMoveFile(ctx, "source", "../dst"); return err }},
		{"copy root", storagecore.ErrForbidden, func() error { _, err := disk.CopyMoveFile(ctx, "source", ""); return err }},
		{"copy without generation", storagecore.ErrUnsupported, func() error { _, err := disk.CopyMoveFile(ctx, "source", "dst"); return err }},
		{"delete file canceled", context.Canceled, func() error { return disk.DeleteMoveFile(canceled, "source", "1") }},
		{"delete file invalid path", storagecore.ErrForbidden, func() error { return disk.DeleteMoveFile(ctx, "../file", "1") }},
		{"delete directory canceled", context.Canceled, func() error { return disk.DeleteMoveDirectory(canceled, "source") }},
		{"delete directory invalid path", storagecore.ErrForbidden, func() error { return disk.DeleteMoveDirectory(ctx, "../source") }},
		{"delete directory root", storagecore.ErrForbidden, func() error { return disk.DeleteMoveDirectory(ctx, "") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.call(); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
	if err := disk.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := disk.CopyMoveFile(ctx, "source", "dst"); err == nil {
		t.Fatal("closed disk allowed a move copy")
	}
	if err := disk.DeleteMoveFile(ctx, "source", "1"); err == nil {
		t.Fatal("closed disk allowed a move deletion")
	}
	if err := disk.DeleteMoveDirectory(ctx, "source"); err == nil {
		t.Fatal("closed disk allowed directory cleanup")
	}
}

// TestGCSMoveReportsProviderReadFailures preserves errors when source identity or directory contents cannot be read.
func TestGCSMoveReportsProviderReadFailures(t *testing.T) {
	ctx := context.Background()
	disk := newFakeGCSDriver(&fakeGCSObject{attrsErr: storage.ErrObjectNotExist}, nil)
	if _, err := disk.CopyMoveFile(ctx, "source", "dst"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("copy with missing source = %v", err)
	}
	bucket := disk.client.Bucket(disk.bucket).(*fakeGCSBucket)
	bucket.objectsErr = &googleapi.Error{Code: 403}
	if err := disk.DeleteMoveDirectory(ctx, "source"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("directory cleanup with failed list = %v", err)
	}
}

// TestWriteStreamEnablesResumableUpload checks the chunk size and abort behavior of a stream write.
func TestWriteStreamEnablesResumableUpload(t *testing.T) {
	obj := &fakeGCSObject{}
	d := &driver{client: fakeGCSClient{bucket: &fakeGCSBucket{object: obj}}}
	if err := d.WriteStream(t.Context(), "report", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("nil reader: %v", err)
	}
	failed := errors.New("source read failed")
	err := d.WriteStream(t.Context(), "report", io.MultiReader(strings.NewReader("prefix"), iotest.ErrReader(failed)))
	if !errors.Is(err, failed) || obj.chunkSize != 4<<20 || obj.closeCalls != 0 || obj.abortCalls != 1 || !errors.Is(obj.abortWith, failed) {
		t.Fatalf("stream error %v, chunk size %d, closes %d, aborts %d", err, obj.chunkSize, obj.closeCalls, obj.abortCalls)
	}
}

type stuckStream struct{}

// Read models a source that repeatedly returns no data and no error.
func (stuckStream) Read([]byte) (int, error) { return 0, nil }

// TestWriteStreamAbortsReaderWithoutProgress prevents a stuck reader from spinning indefinitely.
func TestWriteStreamAbortsReaderWithoutProgress(t *testing.T) {
	obj := &fakeGCSObject{}
	d := &driver{client: fakeGCSClient{bucket: &fakeGCSBucket{object: obj}}}
	err := d.WriteStream(t.Context(), "report", stuckStream{})
	if !errors.Is(err, io.ErrNoProgress) || obj.closeCalls != 0 || obj.abortCalls != 1 {
		t.Fatalf("stream error %v, closes %d, aborts %d", err, obj.closeCalls, obj.abortCalls)
	}
}

// TestGCSMakeDirRecognizesOnlyEmptyMarkers checks idempotence and precondition failure handling.
func TestGCSMakeDirRecognizesOnlyEmptyMarkers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		size     int64
		attrsErr error
		want     error
	}{
		{name: "empty marker"},
		{name: "nonempty raw object", size: 1, want: storagecore.ErrConflict},
		{name: "object disappeared", attrsErr: storage.ErrObjectNotExist, want: storagecore.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := newFakeGCSDriver(&fakeGCSObject{
				writeErr: &googleapi.Error{Code: 412},
				attrs:    &storage.ObjectAttrs{Name: "dir/", Size: tc.size},
				attrsErr: tc.attrsErr,
			}, nil)
			if err := disk.MakeDir(t.Context(), "dir"); !errors.Is(err, tc.want) {
				t.Fatalf("MakeDir = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestGCSDirectoryCleanupPinsMarkerGeneration rejects ambiguity and a concurrent replacement.
func TestGCSDirectoryCleanupPinsMarkerGeneration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		objects     []*storage.ObjectAttrs
		providerErr error
		generation  int64
		want        error
	}{
		{name: "no marker"},
		{name: "empty marker", objects: []*storage.ObjectAttrs{{Name: "dir/", Generation: 7}}, generation: 7},
		{name: "nonempty marker", objects: []*storage.ObjectAttrs{{Name: "dir/", Size: 1, Generation: 7}}, want: storagecore.ErrConflict},
		{name: "missing generation", objects: []*storage.ObjectAttrs{{Name: "dir/"}}, want: storagecore.ErrConflict},
		{name: "descendant still exists", objects: []*storage.ObjectAttrs{{Name: "dir/", Generation: 7}, {Name: "dir/child"}}, want: storagecore.ErrForbidden},
		{name: "marker changed after listing", objects: []*storage.ObjectAttrs{{Name: "dir/", Generation: 7}}, providerErr: &googleapi.Error{Code: 412}, generation: 7, want: storagecore.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bucket := &fakeGCSBucket{objects: tc.objects, generationError: tc.providerErr}
			disk := &driver{client: fakeGCSClient{bucket: bucket}}
			if err := disk.DeleteMoveDirectory(t.Context(), "dir"); !errors.Is(err, tc.want) {
				t.Fatalf("DeleteMoveDirectory = %v, want %v", err, tc.want)
			}
			if bucket.deleteGeneration != tc.generation {
				t.Fatalf("deleted generation = %v, want %v", bucket.deleteGeneration, tc.generation)
			}
		})
	}
}

// TestGCSMoveWalkRejectsUnrepresentableSources covers file collisions with implicit and explicit directories.
func TestGCSMoveWalkRejectsUnrepresentableSources(t *testing.T) {
	file := &storage.ObjectAttrs{Name: "dir/path"}
	child := &storage.ObjectAttrs{Name: "dir/path/child"}
	marker := &storage.ObjectAttrs{Name: "dir/path/"}
	nestedMarker := &storage.ObjectAttrs{Name: "dir/path/nested/"}
	for _, objects := range [][]*storage.ObjectAttrs{{file, child}, {child, file}, {file, marker}, {file, nestedMarker}} {
		bucket := &fakeGCSBucket{object: &fakeGCSObject{attrsErr: storage.ErrObjectNotExist}, objects: objects}
		tree := gcsMoveTree{&driver{client: fakeGCSClient{bucket: bucket}}}
		err := tree.Walk(t.Context(), "dir", func(storagecore.Entry) error {
			t.Fatal("walk emitted an entry from an ambiguous source")
			return nil
		})
		if !errors.Is(err, storagecore.ErrConflict) {
			t.Fatalf("Walk error = %v", err)
		}
	}
	bucket := &fakeGCSBucket{object: &fakeGCSObject{attrs: &storage.ObjectAttrs{Name: "dir"}}}
	tree := gcsMoveTree{&driver{client: fakeGCSClient{bucket: bucket}}}
	if err := tree.Walk(t.Context(), "dir", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("Walk accepted source replaced by a file: %v", err)
	}
}
