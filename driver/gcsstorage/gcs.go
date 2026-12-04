package gcsstorage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/iterator"
	"google.golang.org/api/option"
	storageapi "google.golang.org/api/storage/v1"

	"github.com/goforj/storage/storagecore"
)

// init registers package integration before callers construct storage.
func init() {
	storagecore.RegisterDriver("gcs", func(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
		return newFromDiskConfig(ctx, cfg)
	})
}

type driver struct {
	client    gcsClient
	bucket    string
	prefix    string
	emulator  bool
	closed    atomic.Bool
	closeOnce sync.Once
	closeErr  error
}

type gcsClient interface {
	Bucket(name string) gcsBucketHandle
	ListObjectsPage(ctx context.Context, bucket, prefix, cursor string, limit int) (*storageapi.Objects, error)
	Close() error
}

type gcsBucketHandle interface {
	Object(name string) gcsObjectHandle
	CreateMarker(ctx context.Context, key string) error
	CopyGeneration(ctx context.Context, src, dst string, generation int64) error
	DeleteGeneration(ctx context.Context, key string, generation int64) error
	Objects(ctx context.Context, q *storage.Query) gcsObjectIterator
	SignedURL(name string, opts *storage.SignedURLOptions) (string, error)
}

type gcsObjectHandle interface {
	NewReader(ctx context.Context) (io.ReadCloser, error)
	NewWriter(ctx context.Context, chunkSize int) gcsWriter
	Delete(ctx context.Context) error
	Attrs(ctx context.Context) (*storage.ObjectAttrs, error)
}

type gcsWriter interface {
	io.WriteCloser
	CloseWithError(err error) error
}

type gcsObjectIterator interface {
	Next() (*storage.ObjectAttrs, error)
}

type realGCSClient struct {
	client *storage.Client
	json   *storageapi.Service
}

type realGCSBucket struct {
	bucket *storage.BucketHandle
}

type realGCSObject struct {
	object *storage.ObjectHandle
}

type realGCSObjectIterator struct {
	iterator *storage.ObjectIterator
}

// Config defines a GCS-backed storage disk.
// @group GoDoc
type Config struct {
	Bucket          string
	CredentialsJSON string
	Endpoint        string
	Prefix          string
}

// DriverName returns the registry identifier for Google Cloud Storage.
func (Config) DriverName() string { return "gcs" }

// ResolvedConfig maps GCS-specific settings into storagecore's shared configuration.
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver:             "gcs",
		GCSBucket:          c.Bucket,
		GCSCredentialsJSON: c.CredentialsJSON,
		GCSEndpoint:        c.Endpoint,
		Prefix:             c.Prefix,
	}
}

// New opens a GCS disk for an existing bucket. This example uses Google Application Default Credentials.
// @group Driver Constructors
//
// Example: gcs storage
//
//	disk, err := gcsstorage.New(context.Background(), gcsstorage.Config{
//		Bucket: "uploads",
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.Close()
func New(ctx context.Context, cfg Config) (storagecore.Storage, error) {
	return newFromDiskConfig(ctx, cfg.ResolvedConfig())
}

// newFromDiskConfig validates the bucket and prefix before constructing the GCS client.
func newFromDiskConfig(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.GCSBucket == "" {
		return nil, fmt.Errorf("storage: gcs storage requires GCSBucket")
	}
	prefix, err := storagecore.NormalizePath(cfg.Prefix)
	if err != nil {
		return nil, err
	}
	client, err := newClient(ctx, cfg)
	if err != nil {
		return nil, err
	}
	return &driver{
		client:   client,
		bucket:   cfg.GCSBucket,
		prefix:   prefix,
		emulator: cfg.GCSEndpoint != "",
	}, nil
}

// newClient configures credentials and emulator transport without inheriting ambient auth for emulators.
func newClient(ctx context.Context, cfg storagecore.ResolvedConfig) (gcsClient, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var opts []option.ClientOption
	var endpoint string
	if cfg.GCSCredentialsJSON != "" {
		opts = append(opts, option.WithCredentialsJSON([]byte(cfg.GCSCredentialsJSON)))
	}
	if cfg.GCSEndpoint != "" {
		var err error
		endpoint, err = normalizeEndpoint(cfg.GCSEndpoint)
		if err != nil {
			return nil, err
		}
		opts = append(opts, option.WithEndpoint(endpoint))
		if cfg.GCSCredentialsJSON == "" {
			opts = append(opts, option.WithoutAuthentication())
		}
	}
	cursorOpts, err := cursorClientOptions(endpoint, opts)
	if err != nil {
		return nil, err
	}
	jsonClient, err := storageapi.NewService(ctx, cursorOpts...)
	if err != nil {
		return nil, err
	}
	client, err := storage.NewClient(ctx, opts...)
	if err != nil {
		return nil, err
	}
	return realGCSClient{client: client, json: jsonClient}, nil
}

// Get reads one object and preserves both transfer and reader-close failures.
func (d *driver) Get(ctx context.Context, p string) ([]byte, error) {
	ctx = normalizeContext(ctx)
	rc, err := d.ReadStream(ctx, p)
	if err != nil {
		return nil, err
	}
	var data bytes.Buffer
	_, err = copyContext(ctx, &data, rc)
	closeErr := rc.Close()
	if err != nil {
		return nil, joinCleanup(wrapError(err), wrapError(closeErr))
	}
	if closeErr != nil {
		return nil, wrapError(closeErr)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return data.Bytes(), nil
}

// ReadStream opens an object using the same logical path as Get.
func (d *driver) ReadStream(ctx context.Context, p string) (io.ReadCloser, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	key, err := d.key(p)
	if err != nil {
		return nil, err
	}
	if d.stripPrefix(key) == "" {
		return nil, fmt.Errorf("%w: logical root cannot be read as an object", storagecore.ErrForbidden)
	}
	rc, err := d.client.Bucket(d.bucket).Object(key).NewReader(ctx)
	if err != nil {
		return nil, wrapError(err)
	}
	return rc, nil
}

// Put uploads an object and aborts the writer if copying or cancellation fails.
func (d *driver) Put(ctx context.Context, p string, contents []byte) error {
	return d.write(ctx, p, bytes.NewReader(contents), 0)
}

// WriteStream uploads from a reader with a bounded resumable-upload buffer.
func (d *driver) WriteStream(ctx context.Context, p string, src io.Reader) error {
	return d.write(ctx, p, src, 4<<20)
}

// write commits the object only after the source reaches EOF.
func (d *driver) write(ctx context.Context, p string, src io.Reader, chunkSize int) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if src == nil {
		return fmt.Errorf("%w: a GCS upload reader is required", storagecore.ErrForbidden)
	}
	key, err := d.key(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" {
		return fmt.Errorf("%w: logical root cannot be used as an object", storagecore.ErrForbidden)
	}
	w := d.client.Bucket(d.bucket).Object(key).NewWriter(ctx, chunkSize)
	if _, err := copyContext(ctx, w, src); err != nil {
		return joinCleanup(wrapError(err), wrapError(w.CloseWithError(err)))
	}
	if err := ctx.Err(); err != nil {
		return joinCleanup(err, wrapError(w.CloseWithError(err)))
	}
	if err := w.Close(); err != nil {
		return wrapError(err)
	}
	return nil
}

// MakeDir creates a directory marker without replacing an existing object.
func (d *driver) MakeDir(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" {
		return nil
	}
	bucket := d.client.Bucket(d.bucket)
	marker := key + "/"
	if err := wrapError(bucket.CreateMarker(ctx, marker)); !errors.Is(err, storagecore.ErrConflict) {
		return err
	}
	attrs, err := bucket.Object(marker).Attrs(ctx)
	if err != nil {
		return wrapError(err)
	}
	return checkMarker(attrs)
}

// Delete rejects non-empty virtual directories before deleting their marker.
func (d *driver) Delete(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" {
		return fmt.Errorf("%w: logical root cannot be deleted", storagecore.ErrForbidden)
	}
	entry, err := d.Stat(ctx, p)
	if err != nil {
		return err
	}
	if entry.IsDir {
		return d.DeleteMoveDirectory(ctx, p)
	}
	if err := d.client.Bucket(d.bucket).Object(key).Delete(ctx); err != nil {
		return wrapError(err)
	}
	return nil
}

// DeleteMoveDirectory removes only an empty directory marker, even if a file appears at its logical path.
func (d *driver) DeleteMoveDirectory(ctx context.Context, p string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(p)
	if err != nil {
		return err
	}
	if d.stripPrefix(key) == "" {
		return fmt.Errorf("%w: logical root cannot be deleted", storagecore.ErrForbidden)
	}
	marker := key + "/"
	bucket := d.client.Bucket(d.bucket)
	it := bucket.Objects(ctx, &storage.Query{Prefix: marker})
	var generation int64
	for {
		attrs, iterErr := it.Next()
		if iterErr == iterator.Done {
			break
		}
		if iterErr != nil {
			return wrapError(iterErr)
		}
		if attrs.Name != marker {
			return fmt.Errorf("%w: directory not empty", storagecore.ErrForbidden)
		}
		if err := checkMarker(attrs); err != nil {
			return err
		}
		if attrs.Generation <= 0 {
			return fmt.Errorf("%w: directory marker %q has no generation", storagecore.ErrConflict, marker)
		}
		generation = attrs.Generation
	}
	if generation == 0 {
		return nil
	}
	return wrapError(bucket.DeleteGeneration(ctx, marker, generation))
}

// checkMarker rejects objects whose names end in a slash but contain data.
func checkMarker(attrs *storage.ObjectAttrs) error {
	if attrs.Size != 0 {
		return fmt.Errorf("%w: object %q contains data and cannot be used as a directory marker", storagecore.ErrConflict, attrs.Name)
	}
	return nil
}

// Stat distinguishes objects, explicit markers, and implicit prefix directories.
func (d *driver) Stat(ctx context.Context, p string) (storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return storagecore.Entry{}, err
	}
	if err := ctx.Err(); err != nil {
		return storagecore.Entry{}, err
	}
	key, err := d.key(p)
	if err != nil {
		return storagecore.Entry{}, err
	}
	if d.stripPrefix(key) == "" {
		return storagecore.Entry{IsDir: true}, nil
	}
	attrs, err := d.client.Bucket(d.bucket).Object(key).Attrs(ctx)
	if err == nil {
		return storagecore.Entry{Path: d.stripPrefix(key), Size: attrs.Size, IsDir: false}, nil
	}
	if !isNotFound(err) {
		return storagecore.Entry{}, wrapError(err)
	}
	if _, dirErr := d.client.Bucket(d.bucket).Object(key + "/").Attrs(ctx); dirErr == nil {
		return storagecore.Entry{Path: d.stripPrefix(key), IsDir: true}, nil
	} else if !isNotFound(dirErr) {
		return storagecore.Entry{}, wrapError(dirErr)
	}
	prefix := key
	if prefix != "" {
		prefix += "/"
	}
	it := d.client.Bucket(d.bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	if _, iterErr := it.Next(); iterErr == nil {
		return storagecore.Entry{Path: d.stripPrefix(key), IsDir: true}, nil
	} else if iterErr != iterator.Done {
		return storagecore.Entry{}, wrapError(iterErr)
	}
	return storagecore.Entry{}, wrapError(err)
}

// Exists checks concrete object attributes and does not report virtual directories.
func (d *driver) Exists(ctx context.Context, p string) (bool, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	key, err := d.key(p)
	if err != nil {
		return false, err
	}
	if d.stripPrefix(key) == "" {
		return false, nil
	}
	_, err = d.client.Bucket(d.bucket).Object(key).Attrs(ctx)
	if err != nil {
		if isNotFound(err) {
			return false, nil
		}
		return false, wrapError(err)
	}
	return true, nil
}

// List uses GCS delimiter queries to return sorted immediate logical children.
func (d *driver) List(ctx context.Context, p string) ([]storagecore.Entry, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	prefix, err := d.key(p)
	if err != nil {
		return nil, err
	}
	if prefix != "" && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	it := d.client.Bucket(d.bucket).Objects(ctx, &storage.Query{
		Prefix:    prefix,
		Delimiter: "/",
	})

	var entries []storagecore.Entry
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		obj, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return nil, wrapError(err)
		}
		if obj.Prefix != "" {
			rel := strings.TrimSuffix(d.stripPrefix(obj.Prefix), "/")
			if err := storagecore.ValidateEntryPath(rel); err != nil {
				return nil, err
			}
			if rel != "" {
				entries = append(entries, storagecore.Entry{Path: rel, IsDir: true})
			}
			continue
		}
		if strings.HasSuffix(obj.Name, "/") {
			continue
		}
		rel := d.stripPrefix(obj.Name)
		if rel == "" {
			continue
		}
		if err := storagecore.ValidateEntryPath(rel); err != nil {
			return nil, err
		}
		entries = append(entries, storagecore.Entry{
			Path:  rel,
			Size:  obj.Size,
			IsDir: false,
		})
	}
	slices.SortFunc(entries, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	return entries, nil
}

// ListPage paginates the deterministic snapshot returned by ListContext.
func (d *driver) ListPage(ctx context.Context, p string, offset, limit int) (storagecore.ListPageResult, error) {
	entries, err := d.List(ctx, p)
	if err != nil {
		return storagecore.ListPageResult{}, err
	}
	return storagecore.PaginateEntries(entries, offset, limit), nil
}

// Walk scans one object prefix, synthesizes parent directories, and emits sorted entries.
func (d *driver) Walk(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	return d.walk(ctx, p, fn, false)
}

// gcsMoveTree validates raw object kinds before a directory move writes its destination.
type gcsMoveTree struct {
	*driver
}

// Walk rejects source objects that cannot be represented by a directory move.
func (d gcsMoveTree) Walk(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	return d.walk(ctx, p, fn, true)
}

// walk collects logical entries and optionally rejects ambiguous move sources.
func (d *driver) walk(ctx context.Context, p string, fn func(storagecore.Entry) error, moving bool) error {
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
	prefix, err := d.key(p)
	if err != nil {
		return err
	}
	requestedPath := d.stripPrefix(prefix)
	if prefix != "" {
		if requestedPath != "" {
			if attrs, err := d.client.Bucket(d.bucket).Object(prefix).Attrs(ctx); err == nil {
				if moving {
					return fmt.Errorf("%w: move source %q was replaced by a file", storagecore.ErrConflict, requestedPath)
				}
				return fn(storagecore.Entry{Path: requestedPath, Size: attrs.Size})
			} else if !isNotFound(err) {
				return wrapError(err)
			}
		}
		prefix += "/"
	}

	seenDirs := map[string]struct{}{}
	entryByPath := map[string]storagecore.Entry{}
	record := func(entry storagecore.Entry) error {
		if existing, ok := entryByPath[entry.Path]; moving && ok && existing.IsDir != entry.IsDir {
			return fmt.Errorf("%w: %q is both a file and a directory", storagecore.ErrConflict, entry.Path)
		}
		entryByPath[entry.Path] = entry
		return nil
	}
	found := requestedPath == ""
	it := d.client.Bucket(d.bucket).Objects(ctx, &storage.Query{Prefix: prefix})
	for {
		obj, err := it.Next()
		if err == iterator.Done {
			break
		}
		if err != nil {
			return wrapError(err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if obj.Name == "" {
			continue
		}
		found = true
		if err := storagecore.ValidateEntryPath(strings.TrimSuffix(d.stripPrefix(obj.Name), "/")); err != nil {
			return err
		}
		if strings.HasSuffix(obj.Name, "/") {
			if moving {
				if err := checkMarker(obj); err != nil {
					return err
				}
			}
			dir := strings.TrimSuffix(d.stripPrefix(obj.Name), "/")
			if dir != "" && dir != requestedPath && (requestedPath == "" || strings.HasPrefix(dir, requestedPath+"/")) {
				if err := record(storagecore.Entry{Path: dir, IsDir: true}); err != nil {
					return err
				}
				for _, parent := range recursiveParentDirs(dir + "/marker") {
					if parent != requestedPath && (requestedPath == "" || strings.HasPrefix(parent, requestedPath+"/")) {
						if err := record(storagecore.Entry{Path: parent, IsDir: true}); err != nil {
							return err
						}
					}
				}
			}
			continue
		}
		rel := d.stripPrefix(obj.Name)
		if rel == "" {
			continue
		}
		for _, dir := range recursiveParentDirs(rel) {
			if dir == requestedPath || (requestedPath != "" && !strings.HasPrefix(dir, requestedPath+"/")) {
				continue
			}
			if _, ok := seenDirs[dir]; ok {
				continue
			}
			seenDirs[dir] = struct{}{}
			if err := record(storagecore.Entry{Path: dir, IsDir: true}); err != nil {
				return err
			}
		}
		if err := record(storagecore.Entry{Path: rel, Size: obj.Size}); err != nil {
			return err
		}
	}
	if !found {
		return fmt.Errorf("%w: object not found", storagecore.ErrNotFound)
	}
	entries := make([]storagecore.Entry, 0, len(entryByPath))
	for _, entry := range entryByPath {
		entries = append(entries, entry)
	}
	slices.SortFunc(entries, func(a, b storagecore.Entry) int {
		return strings.Compare(a.Path, b.Path)
	})
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(entry); err != nil {
			return err
		}
	}
	return nil
}

// Copy uses a provider rewrite to preserve object data and metadata without downloading it.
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
		return fmt.Errorf("%w: logical root cannot be copied", storagecore.ErrForbidden)
	}
	bucket := d.client.Bucket(d.bucket)
	source := storagecore.JoinPrefix(d.prefix, srcPath)
	if srcPath == dstPath {
		_, err := bucket.Object(source).Attrs(ctx)
		return wrapError(err)
	}
	return wrapError(bucket.CopyGeneration(ctx, source, storagecore.JoinPrefix(d.prefix, dstPath), 0))
}

// Move delegates directory trees to storagecore and otherwise copies before deleting.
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
	if srcEntry.IsDir {
		return storagecore.MoveDir(ctx, gcsMoveTree{d}, src, dst)
	}
	revision, err := d.CopyMoveFile(ctx, srcPath, dstPath)
	if err != nil {
		return err
	}
	return d.DeleteMoveFile(ctx, srcPath, revision)
}

// CopyMoveFile copies from the observed source generation without downloading its contents.
func (d *driver) CopyMoveFile(ctx context.Context, src, dst string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	srcKey, err := d.key(src)
	if err != nil {
		return "", err
	}
	dstKey, err := d.key(dst)
	if err != nil {
		return "", err
	}
	if d.stripPrefix(srcKey) == "" || d.stripPrefix(dstKey) == "" {
		return "", fmt.Errorf("%w: copy requires non-root paths", storagecore.ErrForbidden)
	}
	bucket := d.client.Bucket(d.bucket)
	attrs, err := bucket.Object(srcKey).Attrs(ctx)
	if err != nil {
		return "", wrapError(err)
	}
	if attrs.Generation <= 0 {
		return "", fmt.Errorf("%w: GCS provider did not supply a source generation", storagecore.ErrUnsupported)
	}
	return strconv.FormatInt(attrs.Generation, 10), wrapError(bucket.CopyGeneration(ctx, srcKey, dstKey, attrs.Generation))
}

// DeleteMoveFile keeps the current object when it no longer matches the copied generation.
func (d *driver) DeleteMoveFile(ctx context.Context, src, revision string) error {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := d.key(src)
	if err != nil {
		return err
	}
	generation, err := strconv.ParseInt(revision, 10, 64)
	if err != nil || generation <= 0 || d.stripPrefix(key) == "" {
		return fmt.Errorf("%w: conditional deletion requires an object path and generation", storagecore.ErrForbidden)
	}
	return wrapError(d.client.Bucket(d.bucket).DeleteGeneration(ctx, key, generation))
}

// URL creates a fifteen-minute signed GET URL and rejects emulator-backed stores.
func (d *driver) URL(ctx context.Context, p string) (string, error) {
	ctx = normalizeContext(ctx)
	if err := d.closedError(); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if d.emulator {
		return "", storagecore.ErrUnsupported
	}
	key, err := d.key(p)
	if err != nil {
		return "", err
	}
	if d.stripPrefix(key) == "" {
		return "", fmt.Errorf("%w: logical root does not have an object URL", storagecore.ErrForbidden)
	}
	url, err := d.client.Bucket(d.bucket).SignedURL(key, &storage.SignedURLOptions{
		Method:  "GET",
		Expires: time.Now().Add(15 * time.Minute),
	})
	if err != nil {
		return "", wrapError(err)
	}
	return url, nil
}

// key normalizes a logical path before joining the configured object prefix.
func (d *driver) key(p string) (string, error) {
	normalized, err := storagecore.NormalizePath(p)
	if err != nil {
		return "", err
	}
	return storagecore.JoinPrefix(d.prefix, normalized), nil
}

// stripPrefix removes only an exact configured component from a GCS object name.
func (d *driver) stripPrefix(k string) string {
	if d.prefix == "" {
		return k
	}
	if k == d.prefix {
		return ""
	}
	return strings.TrimPrefix(k, d.prefix+"/")
}

// recursiveParentDirs returns each directory implied by an object path from shallowest to deepest.
func recursiveParentDirs(p string) []string {
	dir := path.Dir(p)
	if dir == "." || dir == "" {
		return nil
	}
	parts := strings.Split(dir, "/")
	out := make([]string, 0, len(parts))
	for i := range parts {
		out = append(out, strings.Join(parts[:i+1], "/"))
	}
	return out
}

// wrapError maps GCS missing and authorization failures to portable storage errors.
func wrapError(err error) error {
	if err == nil {
		return nil
	}
	if isNotFound(err) {
		return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
	}
	if isForbidden(err) {
		return fmt.Errorf("%w: %w", storagecore.ErrForbidden, err)
	}
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) && apiErr.Code == http.StatusPreconditionFailed {
		return fmt.Errorf("%w: %w", storagecore.ErrConflict, err)
	}
	return err
}

// isForbidden recognizes GCS API responses for unauthenticated or unauthorized requests.
func isForbidden(err error) bool {
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && (apiErr.Code == http.StatusForbidden || apiErr.Code == http.StatusUnauthorized)
}

// normalizeEndpoint validates an emulator URL and supplies GCS's JSON API path when omitted.
func normalizeEndpoint(endpoint string) (string, error) {
	parsed, err := url.Parse(endpoint)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", fmt.Errorf("storage: gcs endpoint must be an absolute http or https URL")
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("storage: gcs endpoint must not contain user info, a query, or a fragment")
	}
	if parsed.Path == "" || parsed.Path == "/" {
		parsed.Path = "/storage/v1/"
	}
	return strings.TrimRight(parsed.String(), "/") + "/", nil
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

// copyContext transfers bytes while checking cancellation between read cycles.
func copyContext(ctx context.Context, dst io.Writer, src io.Reader) (int64, error) {
	buffer := make([]byte, 32*1024)
	var total int64
	emptyReads := 0
	for {
		if err := ctx.Err(); err != nil {
			return total, err
		}
		read, readErr := src.Read(buffer)
		if read > 0 {
			emptyReads = 0
			written, writeErr := dst.Write(buffer[:read])
			total += int64(written)
			if writeErr != nil {
				return total, writeErr
			}
			if written != read {
				return total, io.ErrShortWrite
			}
		} else if readErr == nil {
			emptyReads++
			if emptyReads == 100 {
				return total, io.ErrNoProgress
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			return total, readErr
		}
	}
}

// Close terminally releases the GCS client exactly once.
func (d *driver) Close() error {
	d.closeOnce.Do(func() {
		d.closed.Store(true)
		if d.client != nil {
			d.closeErr = d.client.Close()
		}
	})
	return d.closeErr
}

// closedError prevents work from starting after the GCS client has been released.
func (d *driver) closedError() error {
	if d.closed.Load() {
		return fmt.Errorf("storage: gcs: %w", fs.ErrClosed)
	}
	return nil
}

// isNotFound recognizes both native GCS absence and HTTP 404 responses.
func isNotFound(err error) bool {
	if errors.Is(err, storage.ErrObjectNotExist) {
		return true
	}
	var apiErr *googleapi.Error
	return errors.As(err, &apiErr) && apiErr.Code == http.StatusNotFound
}

// Bucket adapts a concrete GCS bucket handle to the driver's testable interface.
func (c realGCSClient) Bucket(name string) gcsBucketHandle {
	return realGCSBucket{bucket: c.client.Bucket(name)}
}

// Close releases the concrete Google Cloud Storage client.
func (c realGCSClient) Close() error {
	return c.client.Close()
}

// Object adapts one concrete GCS object handle to the driver's testable interface.
func (b realGCSBucket) Object(name string) gcsObjectHandle {
	return realGCSObject{object: b.bucket.Object(name)}
}

// CreateMarker writes an empty object only when the name has no live object.
func (b realGCSBucket) CreateMarker(ctx context.Context, key string) error {
	w := b.bucket.Object(key).If(storage.Conditions{DoesNotExist: true}).NewWriter(ctx)
	w.ChunkSize = 0
	return w.Close()
}

// CopyGeneration optionally conditions the rewrite on the current source generation.
func (b realGCSBucket) CopyGeneration(ctx context.Context, src, dst string, generation int64) error {
	source := b.bucket.Object(src)
	if generation > 0 {
		source = source.If(storage.Conditions{GenerationMatch: generation})
	}
	_, err := b.bucket.Object(dst).CopierFrom(source).Run(ctx)
	return err
}

// DeleteGeneration conditions deletion on the current generation, including in versioned buckets.
func (b realGCSBucket) DeleteGeneration(ctx context.Context, key string, generation int64) error {
	return b.bucket.Object(key).If(storage.Conditions{GenerationMatch: generation}).Delete(ctx)
}

// Objects adapts a GCS query iterator to the driver's testable interface.
func (b realGCSBucket) Objects(ctx context.Context, q *storage.Query) gcsObjectIterator {
	return realGCSObjectIterator{iterator: b.bucket.Objects(ctx, q)}
}

// SignedURL delegates signed URL generation to the concrete bucket handle.
func (b realGCSBucket) SignedURL(name string, opts *storage.SignedURLOptions) (string, error) {
	return b.bucket.SignedURL(name, opts)
}

// NewReader opens a context-bound GCS object download.
func (o realGCSObject) NewReader(ctx context.Context) (io.ReadCloser, error) {
	return o.object.NewReader(ctx)
}

// NewWriter selects a single request for buffered input or resumable chunks for streams.
func (o realGCSObject) NewWriter(ctx context.Context, chunkSize int) gcsWriter {
	w := o.object.NewWriter(ctx)
	w.ChunkSize = chunkSize
	return w
}

// Delete removes the concrete GCS object represented by this adapter.
func (o realGCSObject) Delete(ctx context.Context) error {
	return o.object.Delete(ctx)
}

// Attrs retrieves metadata for the concrete GCS object represented by this adapter.
func (o realGCSObject) Attrs(ctx context.Context) (*storage.ObjectAttrs, error) {
	return o.object.Attrs(ctx)
}

// Next advances the concrete GCS object iterator.
func (it realGCSObjectIterator) Next() (*storage.ObjectAttrs, error) {
	return it.iterator.Next()
}
