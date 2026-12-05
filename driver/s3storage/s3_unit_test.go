package s3storage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/goforj/storage/storagecore"
)

type fakeS3 struct {
	getErr       error
	copyErr      error
	copyInputs   []*s3.CopyObjectInput
	putErr       error
	delErr       error
	headErr      error
	listErr      error
	listOut      *s3.ListObjectsV2Output
	listSeq      []*s3.ListObjectsV2Output
	headOK       bool
	getBody      string
	getReader    io.ReadCloser
	getInputs    []*s3.GetObjectInput
	putInputs    []*s3.PutObjectInput
	deleteInputs []*s3.DeleteObjectInput
	headInputs   []*s3.HeadObjectInput
	listInputs   []*s3.ListObjectsV2Input
	headByKey    map[string]*s3.HeadObjectOutput
	headErrByKey map[string]error
	getHook      func()
	listHook     func()
}

// TestS3InvalidPathsAndThinWrappers covers validation before any SDK request
// and the background-context adapters omitted by the shared contract.
func TestS3InvalidPathsAndThinWrappers(t *testing.T) {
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

// GetObject records read ownership and returns the configured body or failure for cleanup assertions.
func (f *fakeS3) GetObject(ctx context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	f.getInputs = append(f.getInputs, in)
	if f.getHook != nil {
		f.getHook()
	}
	if f.getErr != nil {
		return nil, f.getErr
	}
	if f.getReader != nil {
		return &s3.GetObjectOutput{Body: f.getReader}, nil
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(strings.NewReader(f.getBody))}, nil
}

// PutObject records write inputs before returning the configured service failure.
func (f *fakeS3) PutObject(ctx context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	f.putInputs = append(f.putInputs, in)
	return &s3.PutObjectOutput{}, f.putErr
}

// CopyObject records the source and destination without consuming an object body.
func (f *fakeS3) CopyObject(_ context.Context, in *s3.CopyObjectInput, _ ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	f.copyInputs = append(f.copyInputs, in)
	return &s3.CopyObjectOutput{}, f.copyErr
}

// DeleteObject records conditional deletion inputs before returning the configured service failure.
func (f *fakeS3) DeleteObject(ctx context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	f.deleteInputs = append(f.deleteInputs, in)
	return &s3.DeleteObjectOutput{}, f.delErr
}

// HeadObject allows per-key metadata and failures so object and directory probes can diverge deterministically.
func (f *fakeS3) HeadObject(ctx context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	f.headInputs = append(f.headInputs, in)
	key := aws.ToString(in.Key)
	if out, ok := f.headByKey[key]; ok {
		return out, nil
	}
	if err, ok := f.headErrByKey[key]; ok {
		return nil, err
	}
	if f.headErr != nil {
		return nil, f.headErr
	}
	if f.headOK {
		return &s3.HeadObjectOutput{ETag: aws.String(`"fixture"`)}, nil
	}
	return nil, &types.NotFound{}
}

// ListObjectsV2 consumes a configured page sequence so pagination and cancellation boundaries stay deterministic.
func (f *fakeS3) ListObjectsV2(ctx context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	f.listInputs = append(f.listInputs, in)
	if f.listHook != nil {
		f.listHook()
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	if len(f.listSeq) > 0 {
		out := f.listSeq[0]
		f.listSeq = f.listSeq[1:]
		return out, nil
	}
	if f.listOut != nil {
		return f.listOut, nil
	}
	return &s3.ListObjectsV2Output{}, nil
}

type fakePresign struct {
	err error
	url string
}

// trackedReadCloser records cleanup and can inject a close failure.
type trackedReadCloser struct {
	reader   io.Reader
	closeErr error
	closed   bool
}

// failingReader returns a stable stream failure for lifecycle tests.
type failingReader struct {
	err error
}

// Read returns the configured stream failure.
func (r failingReader) Read([]byte) (int, error) {
	return 0, r.err
}

// Read delegates stream reads to the configured reader.
func (r *trackedReadCloser) Read(p []byte) (int, error) {
	return r.reader.Read(p)
}

// Close records cleanup before returning the configured failure.
func (r *trackedReadCloser) Close() error {
	r.closed = true
	return r.closeErr
}

// PresignGetObject isolates URL behavior from AWS signing while preserving configured failures.
func (f fakePresign) PresignGetObject(ctx context.Context, in *s3.GetObjectInput, _ ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &v4.PresignedHTTPRequest{URL: f.url}, nil
}

// PresignPutObject isolates signing failures in upload tests.
func (f fakePresign) PresignPutObject(context.Context, *s3.PutObjectInput, ...func(*s3.PresignOptions)) (*v4.PresignedHTTPRequest, error) {
	if f.err != nil {
		return nil, f.err
	}
	return &v4.PresignedHTTPRequest{URL: f.url}, nil
}

// TestS3StorageOperations covers the basic object lifecycle against the in-memory client.
func TestS3StorageOperations(t *testing.T) {
	client := &fakeS3{headOK: true, getBody: "data"}
	d := &driver{
		client:  client,
		presign: fakePresign{url: "http://signed"},
		bucket:  "b",
		prefix:  "pre",
	}

	if _, err := d.Get(context.Background(), "file.txt"); err != nil {
		t.Fatalf("Get err: %v", err)
	}
	if err := d.Put(context.Background(), "file.txt", []byte("x")); err != nil {
		t.Fatalf("Put err: %v", err)
	}
	exists, err := d.Exists(context.Background(), "file.txt")
	if err != nil || !exists {
		t.Fatalf("Exists err: %v exists %v", err, exists)
	}
	if _, err := d.URL(context.Background(), "file.txt"); err != nil {
		t.Fatalf("URL err: %v", err)
	}

	client.listOut = &s3.ListObjectsV2Output{
		CommonPrefixes: []types.CommonPrefix{{Prefix: aws.String("pre/dir/")}},
		Contents:       []types.Object{{Key: aws.String("pre/dir/file.txt"), Size: aws.Int64(5)}},
	}
	entries, err := d.List(context.Background(), "")
	if err != nil || len(entries) != 2 {
		t.Fatalf("List err %v entries %v", err, entries)
	}
	if entries[0].Path != "dir" || entries[1].Path != "dir/file.txt" {
		t.Fatalf("List order = %+v", entries)
	}
}

// TestS3Constructors validates required bucket settings and client-construction failures.
func TestS3Constructors(t *testing.T) {
	if got := (Config{}).DriverName(); got != "s3" {
		t.Fatalf("DriverName = %q", got)
	}

	t.Run("missing bucket", func(t *testing.T) {
		_, err := New(context.Background(), Config{Region: "us-east-1"})
		if err == nil {
			t.Fatal("New returned nil error")
		}
	})

	t.Run("missing region", func(t *testing.T) {
		_, err := New(context.Background(), Config{Bucket: "bucket"})
		if err == nil {
			t.Fatal("New returned nil error")
		}
	})

	t.Run("resolved config", func(t *testing.T) {
		cfg := Config{
			Bucket:          "bucket",
			Endpoint:        "http://localhost:9000",
			Region:          "us-east-1",
			AccessKeyID:     "access",
			SecretAccessKey: "secret",
			UsePathStyle:    true,
			UnsignedPayload: true,
			Prefix:          "pre",
		}
		resolved := cfg.ResolvedConfig()
		if resolved.Driver != "s3" || resolved.S3Bucket != "bucket" || !resolved.S3UsePathStyle || !resolved.S3UnsignedPayload || resolved.Prefix != "pre" {
			t.Fatalf("ResolvedConfig = %+v", resolved)
		}
	})

	t.Run("invalid prefix", func(t *testing.T) {
		_, err := New(context.Background(), Config{Bucket: "bucket", Region: "us-east-1", Prefix: "../bad"})
		if !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("New invalid prefix error = %v", err)
		}
	})

	t.Run("partial credentials", func(t *testing.T) {
		for _, cfg := range []Config{
			{Bucket: "bucket", Region: "us-east-1", AccessKeyID: "access"},
			{Bucket: "bucket", Region: "us-east-1", SecretAccessKey: "secret"},
		} {
			if _, err := New(context.Background(), cfg); err == nil {
				t.Fatalf("New(%+v) returned nil error", cfg)
			}
		}
	})

	t.Run("invalid endpoint", func(t *testing.T) {
		for _, endpoint := range []string{"localhost:9000", "ftp://localhost", "http://user@localhost", "http://localhost?query=yes", "http://localhost#fragment"} {
			if _, err := New(context.Background(), Config{Bucket: "bucket", Region: "us-east-1", Endpoint: endpoint}); err == nil {
				t.Fatalf("New endpoint %q returned nil error", endpoint)
			}
		}
	})

	t.Run("canceled setup", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := newFromDiskConfig(ctx, Config{Bucket: "bucket", Region: "us-east-1"}.ResolvedConfig()); !errors.Is(err, context.Canceled) {
			t.Fatalf("setup canceled error = %v", err)
		}
	})

	t.Run("normalize endpoint", func(t *testing.T) {
		endpoint, err := normalizeEndpoint("http://localhost:9000/")
		if err != nil {
			t.Fatalf("normalizeEndpoint: %v", err)
		}
		if endpoint != "http://localhost:9000" {
			t.Fatalf("normalizeEndpoint = %q", endpoint)
		}
	})

	t.Run("load aws config", func(t *testing.T) {
		cfg, err := loadAWSConfig(context.Background(), storagecore.ResolvedConfig{
			S3Region:          "us-east-1",
			S3Endpoint:        "http://localhost:9000",
			S3AccessKeyID:     "access",
			S3SecretAccessKey: "secret",
		})
		if err != nil {
			t.Fatalf("loadAWSConfig: %v", err)
		}
		if cfg.Region != "us-east-1" {
			t.Fatalf("aws config region = %q", cfg.Region)
		}
	})

	t.Run("new from disk success and build error", func(t *testing.T) {
		origBuild := buildS3Clients
		t.Cleanup(func() { buildS3Clients = origBuild })

		buildS3Clients = func(cfg aws.Config, resolved storagecore.ResolvedConfig) (s3API, s3PresignAPI) {
			return &fakeS3{}, fakePresign{url: "http://signed"}
		}
		store, err := newFromDiskConfig(context.Background(), storagecore.ResolvedConfig{
			S3Bucket: "bucket",
			S3Region: "us-east-1",
			Prefix:   "pre",
		})
		if err != nil || store == nil {
			t.Fatalf("newFromDiskConfig success err=%v store=%v", err, store)
		}
	})
}

// TestS3ContextCancellation requires every context entry point to fail before issuing a request.
func TestS3ContextCancellation(t *testing.T) {
	d := &driver{bucket: "bucket", prefix: "pre"}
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
	if err := d.Move(ctx, "file.txt", "move.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Move error = %v", err)
	}
	if _, err := d.URL(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("URL error = %v", err)
	}
}

// TestS3KeyAndPrefixHelpers keeps logical paths confined to the configured key prefix.
func TestS3KeyAndPrefixHelpers(t *testing.T) {
	d := &driver{prefix: "pre"}
	k, err := d.key("file.txt")
	if err != nil {
		t.Fatalf("key error: %v", err)
	}
	if k != "pre/file.txt" {
		t.Fatalf("key got %q", k)
	}
	if got := d.stripPrefix("pre/path/to/file"); got != "path/to/file" {
		t.Fatalf("stripPrefix got %q", got)
	}
}

// TestS3WrapError maps service status and permission errors onto storage sentinels.
func TestS3WrapError(t *testing.T) {
	if err := wrapError(&types.NoSuchKey{}); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for NoSuchKey")
	}
	if err := wrapError(&types.NotFound{}); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for NotFound")
	}
	if !isNotFound(&types.NotFound{}) || !isNotFound(&types.NoSuchKey{}) {
		t.Fatalf("isNotFound should detect known errors")
	}
	if err := wrapError(errors.New("boom")); errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("wrapError should preserve unrelated errors")
	}
	if isNotFound(errors.New("boom")) {
		t.Fatalf("isNotFound should ignore unrelated errors")
	}
	for _, status := range []int{http.StatusConflict, http.StatusPreconditionFailed} {
		responseErr := &smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
			Err:      errors.New("conditional request failed"),
		}
		if err := wrapError(responseErr); !errors.Is(err, storagecore.ErrConflict) || !errors.Is(err, responseErr) {
			t.Errorf("wrapError status %d = %v", status, err)
		}
	}
}

// TestS3WalkAndURLBranches covers file walks, recursive ordering, signing, and callback failures.
func TestS3WalkAndURLBranches(t *testing.T) {
	t.Run("walk file path", func(t *testing.T) {
		client := &fakeS3{headOK: true}
		d := &driver{
			client:  client,
			presign: fakePresign{url: "http://signed"},
			bucket:  "b",
			prefix:  "pre",
		}

		var got []storagecore.Entry
		if err := d.Walk(context.Background(), "file.txt", func(entry storagecore.Entry) error {
			got = append(got, entry)
			return nil
		}); err != nil {
			t.Fatalf("Walk: %v", err)
		}
		if len(got) != 1 || got[0].Path != "file.txt" || got[0].IsDir {
			t.Fatalf("Walk entries = %+v", got)
		}
	})

	t.Run("walk paginated objects and callback error", func(t *testing.T) {
		client := &fakeS3{
			listSeq: []*s3.ListObjectsV2Output{
				{
					Contents:              []types.Object{{Key: aws.String("pre/folder/file-a.txt"), Size: aws.Int64(1)}},
					IsTruncated:           aws.Bool(true),
					NextContinuationToken: aws.String("next"),
				},
				{
					Contents: []types.Object{{Key: aws.String("pre/file-b.txt"), Size: aws.Int64(2)}},
				},
			},
		}
		d := &driver{client: client, bucket: "b", prefix: "pre"}

		var got []string
		stop := errors.New("stop")
		err := d.Walk(context.Background(), "", func(entry storagecore.Entry) error {
			got = append(got, entry.Path)
			if entry.Path == "file-b.txt" {
				return stop
			}
			return nil
		})
		if !errors.Is(err, stop) {
			t.Fatalf("Walk error = %v", err)
		}
		if len(got) == 0 {
			t.Fatal("Walk returned no entries")
		}
	})

	t.Run("url presign error", func(t *testing.T) {
		d := &driver{
			client:  &fakeS3{},
			presign: fakePresign{err: errors.New("boom")},
			bucket:  "b",
			prefix:  "pre",
		}
		if _, err := d.URL(context.Background(), "file.txt"); err == nil {
			t.Fatal("URL returned nil error")
		}
	})

	t.Run("walk head error", func(t *testing.T) {
		d := &driver{
			client: &fakeS3{headErr: errors.New("boom")},
			bucket: "b",
			prefix: "pre",
		}
		if err := d.Walk(context.Background(), "file.txt", func(storagecore.Entry) error { return nil }); err == nil {
			t.Fatal("Walk returned nil error")
		}
	})
}

// TestS3MoreBranches covers missing metadata, paginated listing, copying, and path helpers.
func TestS3MoreBranches(t *testing.T) {
	t.Run("stat and exists not found", func(t *testing.T) {
		d := &driver{client: &fakeS3{}, bucket: "b", prefix: "pre"}
		if _, err := d.Stat(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("Stat missing error = %v", err)
		}
		ok, err := d.Exists(context.Background(), "missing.txt")
		if err != nil || ok {
			t.Fatalf("Exists missing = %v err=%v", ok, err)
		}
	})

	t.Run("list pagination and callback error", func(t *testing.T) {
		client := &fakeS3{
			listSeq: []*s3.ListObjectsV2Output{
				{
					CommonPrefixes:        []types.CommonPrefix{{Prefix: aws.String("pre/dir/")}},
					Contents:              []types.Object{{Key: aws.String("pre/dir/file-a.txt"), Size: aws.Int64(1)}},
					IsTruncated:           aws.Bool(true),
					NextContinuationToken: aws.String("next"),
				},
				{
					Contents: []types.Object{
						{Key: aws.String("pre/dir/file-b.txt"), Size: aws.Int64(2)},
						{Key: aws.String("pre/")},
					},
				},
			},
		}
		d := &driver{client: client, bucket: "b", prefix: "pre"}
		entries, err := d.List(context.Background(), "")
		if err != nil || len(entries) != 3 {
			t.Fatalf("List pagination entries=%v err=%v", entries, err)
		}
	})

	t.Run("copy and move happy path", func(t *testing.T) {
		client := &fakeS3{headOK: true, getBody: "payload"}
		d := &driver{
			client:  client,
			presign: fakePresign{url: "http://signed"},
			bucket:  "b",
			prefix:  "pre",
		}
		if err := d.Copy(context.Background(), "src.txt", "dst.txt"); err != nil {
			t.Fatalf("Copy: %v", err)
		}
		if err := d.Move(context.Background(), "src.txt", "moved.txt"); err != nil {
			t.Fatalf("Move: %v", err)
		}
		if err := d.Delete(context.Background(), "moved.txt"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
	})

	t.Run("key and recursive helpers", func(t *testing.T) {
		d := &driver{}
		if _, err := d.key("../bad"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("key invalid error = %v", err)
		}
		if got := d.stripPrefix("plain/path"); got != "plain/path" {
			t.Fatalf("stripPrefix without prefix = %q", got)
		}
		if dirs := recursiveParentDirs("file.txt"); dirs != nil {
			t.Fatalf("recursiveParentDirs file = %v", dirs)
		}
		if dirs := recursiveParentDirs("a/b/file.txt"); len(dirs) != 2 || dirs[0] != "a" || dirs[1] != "a/b" {
			t.Fatalf("recursiveParentDirs nested = %v", dirs)
		}
	})
}

// TestMakeDirPreservesExistingObjects checks marker creation and idempotent retries.
func TestMakeDirPreservesExistingObjects(t *testing.T) {
	for _, tc := range []struct {
		name string
		size *int64
		head error
		want error
	}{
		{name: "existing empty marker", size: aws.Int64(0)},
		{name: "existing object with data", size: aws.Int64(5), want: storagecore.ErrConflict},
		{name: "unknown size", want: storagecore.ErrConflict},
		{name: "disappeared before the check", head: &types.NotFound{}, want: storagecore.ErrConflict},
		{name: "permission denied", head: &smithy.GenericAPIError{Code: "AccessDenied"}, want: storagecore.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeS3{putErr: &smithy.GenericAPIError{Code: "PreconditionFailed"}, headErr: tc.head}
			if tc.head == nil {
				client.headByKey = map[string]*s3.HeadObjectOutput{"folder/": {ContentLength: tc.size}}
			}
			d := &driver{client: client, bucket: "bucket"}
			if err := d.MakeDir(t.Context(), "folder"); !errors.Is(err, tc.want) {
				t.Fatalf("MakeDir returned %v, want %v", err, tc.want)
			}
			if len(client.putInputs) != 1 || aws.ToString(client.putInputs[0].IfNoneMatch) != "*" || len(client.headInputs) != 1 {
				t.Fatal("expected one conditional create and one exact-key size check")
			}
		})
	}
}

// TestS3DirectoryMarkersAndSafeDelete prevents recursive or ambiguous directory deletion.
func TestS3DirectoryMarkersAndSafeDelete(t *testing.T) {
	t.Run("make directory marker", func(t *testing.T) {
		client := &fakeS3{}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		if err := d.MakeDir(context.Background(), "one/two"); err != nil {
			t.Fatalf("MakeDir: %v", err)
		}
		if len(client.putInputs) != 1 || aws.ToString(client.putInputs[0].Key) != "pre/one/two/" || aws.ToInt64(client.putInputs[0].ContentLength) != 0 {
			t.Fatalf("PutObject marker = %+v", client.putInputs)
		}
	})

	t.Run("walk directory markers", func(t *testing.T) {
		client := &fakeS3{listOut: &s3.ListObjectsV2Output{Contents: []types.Object{
			{Key: aws.String("pre/zeta/")},
			{Key: aws.String("pre/alpha/child/")},
		}}}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		var paths []string
		if err := d.Walk(context.Background(), "", func(entry storagecore.Entry) error {
			if !entry.IsDir {
				t.Fatalf("marker entry is not a directory: %+v", entry)
			}
			paths = append(paths, entry.Path)
			return nil
		}); err != nil {
			t.Fatalf("Walk: %v", err)
		}
		if strings.Join(paths, ",") != "alpha,alpha/child,zeta" {
			t.Fatalf("Walk marker paths = %v", paths)
		}
	})

	t.Run("walk omits requested ancestors", func(t *testing.T) {
		client := &fakeS3{listOut: &s3.ListObjectsV2Output{Contents: []types.Object{
			{Key: aws.String("pre/move-dir/source/file.txt"), Size: aws.Int64(1)},
		}}}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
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

	t.Run("delete empty marker", func(t *testing.T) {
		client := &fakeS3{
			headByKey: map[string]*s3.HeadObjectOutput{"pre/folder/": {}},
			listOut:   &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("pre/folder/"), Size: aws.Int64(0), ETag: aws.String(`"empty"`)}}},
		}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		if err := d.Delete(context.Background(), "folder"); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		if len(client.deleteInputs) != 1 || aws.ToString(client.deleteInputs[0].Key) != "pre/folder/" || aws.ToString(client.deleteInputs[0].IfMatch) != `"empty"` {
			t.Fatalf("DeleteObject = %+v", client.deleteInputs)
		}
	})

	t.Run("reject nonempty directory", func(t *testing.T) {
		client := &fakeS3{
			headByKey: map[string]*s3.HeadObjectOutput{"pre/folder/": {}},
			listOut: &s3.ListObjectsV2Output{Contents: []types.Object{
				{Key: aws.String("pre/folder/")},
				{Key: aws.String("pre/folder/file.txt")},
			}},
		}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		if err := d.Delete(context.Background(), "folder"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Delete nonempty error = %v", err)
		}
		if len(client.deleteInputs) != 0 {
			t.Fatal("DeleteObject called for nonempty directory")
		}
	})

	t.Run("reject truncated directory probe", func(t *testing.T) {
		client := &fakeS3{
			headByKey: map[string]*s3.HeadObjectOutput{"pre/folder/": {}},
			listOut: &s3.ListObjectsV2Output{
				Contents:    []types.Object{{Key: aws.String("pre/folder/")}},
				IsTruncated: aws.Bool(true),
			},
		}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		if err := d.Delete(context.Background(), "folder"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Delete truncated probe error = %v", err)
		}
		if len(client.deleteInputs) != 0 {
			t.Fatal("DeleteObject called after truncated directory probe")
		}
	})
}

// TestS3LogicalRootGuards keeps the configured prefix from becoming a mutable object.
func TestS3LogicalRootGuards(t *testing.T) {
	for _, prefix := range []string{"", "pre"} {
		t.Run("prefix "+prefix, func(t *testing.T) {
			client := &fakeS3{}
			d := &driver{client: client, bucket: "bucket", prefix: prefix}
			if err := d.Put(context.Background(), "", []byte("x")); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Put root error = %v", err)
			}
			if err := d.MakeDir(context.Background(), ""); err != nil {
				t.Fatalf("MakeDir root: %v", err)
			}
			if err := d.Delete(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Delete root error = %v", err)
			}
			if err := d.Copy(context.Background(), "", "copy.txt"); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Copy source root error = %v", err)
			}
			if err := d.Copy(context.Background(), "source.txt", ""); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Copy destination root error = %v", err)
			}
			if err := d.Move(context.Background(), "", "move.txt"); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Move source root error = %v", err)
			}
			if err := d.Move(context.Background(), "source.txt", ""); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Move destination root error = %v", err)
			}
			entry, err := d.Stat(context.Background(), "")
			if err != nil || !entry.IsDir || entry.Path != "" {
				t.Fatalf("Stat root = %+v, %v", entry, err)
			}
			if len(client.putInputs) != 0 || len(client.deleteInputs) != 0 || len(client.getInputs) != 0 || len(client.headInputs) != 0 {
				t.Fatalf("S3 object API called for logical root: put=%d delete=%d get=%d head=%d", len(client.putInputs), len(client.deleteInputs), len(client.getInputs), len(client.headInputs))
			}
		})
	}
}

// TestS3WalkEmptyPrefixedRoot treats an absent configured prefix as an empty logical root.
func TestS3WalkEmptyPrefixedRoot(t *testing.T) {
	client := &fakeS3{}
	d := &driver{client: client, bucket: "bucket", prefix: "pre"}
	called := false
	if err := d.Walk(context.Background(), "", func(storagecore.Entry) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("Walk empty prefixed root: %v", err)
	}
	if called {
		t.Fatal("Walk called callback for empty root")
	}
	if len(client.headInputs) != 0 || len(client.listInputs) != 1 || aws.ToString(client.listInputs[0].Prefix) != "pre/" {
		t.Fatalf("Walk calls: head=%d list=%+v", len(client.headInputs), client.listInputs)
	}
}

// TestS3FileDirectoryCollisionsPreferFiles preserves an exact object when marker keys overlap.
func TestS3FileDirectoryCollisionsPreferFiles(t *testing.T) {
	client := &fakeS3{listOut: &s3.ListObjectsV2Output{
		CommonPrefixes: []types.CommonPrefix{{Prefix: aws.String("pre/item/")}},
		Contents: []types.Object{
			{Key: aws.String("pre/item/child.txt"), Size: aws.Int64(2)},
			{Key: aws.String("pre/item"), Size: aws.Int64(1)},
		},
	}}
	d := &driver{client: client, bucket: "bucket", prefix: "pre"}
	entries, err := d.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 2 || entries[0].Path != "item" || entries[0].IsDir || entries[1].Path != "item/child.txt" {
		t.Fatalf("List collision entries = %+v", entries)
	}

	var walked []storagecore.Entry
	if err := d.Walk(context.Background(), "", func(entry storagecore.Entry) error {
		walked = append(walked, entry)
		return nil
	}); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(walked) != 2 || walked[0].Path != "item" || walked[0].IsDir || walked[1].Path != "item/child.txt" {
		t.Fatalf("Walk collision entries = %+v", walked)
	}
}

// TestS3CopyAndMoveSamePathAreNoOps validates sources without rewriting or deleting them.
func TestS3CopyAndMoveSamePathAreNoOps(t *testing.T) {
	for _, prefix := range []string{"", "pre"} {
		t.Run("prefix "+prefix, func(t *testing.T) {
			key := "file.txt"
			if prefix != "" {
				key = prefix + "/" + key
			}
			client := &fakeS3{
				getBody:   "contents",
				headByKey: map[string]*s3.HeadObjectOutput{key: {ContentLength: aws.Int64(8)}},
			}
			d := &driver{client: client, bucket: "bucket", prefix: prefix}
			if err := d.Copy(context.Background(), "folder/../file.txt", "file.txt"); err != nil {
				t.Fatalf("Copy same path: %v", err)
			}
			if err := d.Move(context.Background(), "file.txt", "file.txt"); err != nil {
				t.Fatalf("Move same path: %v", err)
			}
			if len(client.getInputs) != 0 || len(client.headInputs) != 2 {
				t.Fatalf("source validation calls: get=%d head=%d", len(client.getInputs), len(client.headInputs))
			}
			if len(client.putInputs)+len(client.deleteInputs) != 0 {
				t.Fatal("S3 mutation API called for same-path operation")
			}
		})
	}

	missing := &driver{client: &fakeS3{headErr: &types.NoSuchKey{}}, bucket: "bucket"}
	if err := missing.Copy(context.Background(), "missing.txt", "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Copy missing same path error = %v", err)
	}
	missing.client = &fakeS3{}
	if err := missing.Move(context.Background(), "missing.txt", "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Move missing same path error = %v", err)
	}
}

// TestS3ErrorClassification distinguishes missing, forbidden, and unrelated service failures.
func TestS3ErrorClassification(t *testing.T) {
	for _, err := range []error{
		&smithy.GenericAPIError{Code: "NoSuchKey", Message: "missing"},
		&smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusNotFound}},
			Err:      errors.New("missing"),
		},
	} {
		if wrapped := wrapError(err); !errors.Is(wrapped, storagecore.ErrNotFound) {
			t.Fatalf("not-found error %T classified as %v", err, wrapped)
		}
		if !isNotFound(err) {
			t.Fatalf("isNotFound(%T) = false", err)
		}
	}

	for _, err := range []error{
		&smithy.GenericAPIError{Code: "AccessDenied", Message: "denied"},
		&smithyhttp.ResponseError{
			Response: &smithyhttp.Response{Response: &http.Response{StatusCode: http.StatusForbidden}},
			Err:      errors.New("denied"),
		},
	} {
		if wrapped := wrapError(err); !errors.Is(wrapped, storagecore.ErrForbidden) {
			t.Fatalf("forbidden error %T classified as %v", err, wrapped)
		}
	}
}

// TestS3UnsignedPayloadMiddleware applies unsigned payloads only when explicitly configured.
func TestS3UnsignedPayloadMiddleware(t *testing.T) {
	stack := middleware.NewStack("test", smithyhttp.NewStackRequest)
	if err := stack.Finalize.Add(&v4.ComputePayloadSHA256{}, middleware.After); err != nil {
		t.Fatalf("add compute middleware: %v", err)
	}
	if err := useUnsignedPayload(stack); err != nil {
		t.Fatalf("useUnsignedPayload: %v", err)
	}
	middlewareValue, ok := stack.Finalize.Get((&v4.UnsignedPayload{}).ID())
	if !ok {
		t.Fatal("unsigned payload middleware missing")
	}
	if _, ok := middlewareValue.(*v4.UnsignedPayload); !ok {
		t.Fatalf("payload middleware = %T, want *v4.UnsignedPayload", middlewareValue)
	}

	empty := middleware.NewStack("empty", smithyhttp.NewStackRequest)
	if err := useUnsignedPayload(empty); err != nil {
		t.Fatalf("useUnsignedPayload without compute middleware: %v", err)
	}
}

// TestS3GetContextClosesResponseBody verifies response cleanup errors remain observable.
func TestS3GetContextClosesResponseBody(t *testing.T) {
	closeErr := errors.New("close failed")
	body := &trackedReadCloser{reader: strings.NewReader("contents"), closeErr: closeErr}
	d := &driver{client: &fakeS3{getReader: body}, bucket: "bucket"}
	if _, err := d.Get(context.Background(), "file.txt"); !errors.Is(err, closeErr) {
		t.Fatalf("Get close error = %v", err)
	}
	if !body.closed {
		t.Fatal("Get did not close response body")
	}
}

// TestS3GetContextReadFailureStillCloses verifies failed streams are cleaned up.
func TestS3GetContextReadFailureStillCloses(t *testing.T) {
	readErr := errors.New("read failed")
	body := &trackedReadCloser{reader: failingReader{err: readErr}}
	d := &driver{client: &fakeS3{getReader: body}, bucket: "bucket"}
	if _, err := d.Get(context.Background(), "file.txt"); !errors.Is(err, readErr) {
		t.Fatalf("Get read error = %v", err)
	}
	if !body.closed {
		t.Fatal("Get did not close failed response body")
	}
}

// TestS3ClientFailurePropagation verifies every SDK boundary preserves the
// operation that failed and does not continue into a later mutation.
func TestS3ClientFailurePropagation(t *testing.T) {
	boom := errors.New("sdk failed")

	tests := []struct {
		name   string
		driver *driver
		call   func(*driver) error
	}{
		{name: "get", driver: &driver{client: &fakeS3{getErr: boom}}, call: func(d *driver) error { _, err := d.Get(context.Background(), "file"); return err }},
		{name: "put", driver: &driver{client: &fakeS3{putErr: boom}}, call: func(d *driver) error { return d.Put(context.Background(), "file", nil) }},
		{name: "make directory", driver: &driver{client: &fakeS3{putErr: boom}}, call: func(d *driver) error { return d.MakeDir(context.Background(), "dir") }},
		{name: "delete object", driver: &driver{client: &fakeS3{headOK: true, delErr: boom}}, call: func(d *driver) error { return d.Delete(context.Background(), "file") }},
		{name: "delete directory list", driver: &driver{client: &fakeS3{headByKey: map[string]*s3.HeadObjectOutput{"dir/": {}}, listErr: boom}}, call: func(d *driver) error { return d.Delete(context.Background(), "dir") }},
		{name: "stat object", driver: &driver{client: &fakeS3{headErr: boom}}, call: func(d *driver) error { _, err := d.Stat(context.Background(), "file"); return err }},
		{name: "stat directory marker", driver: &driver{client: &fakeS3{headErrByKey: map[string]error{"dir": &types.NotFound{}, "dir/": boom}}}, call: func(d *driver) error { _, err := d.Stat(context.Background(), "dir"); return err }},
		{name: "stat implicit directory", driver: &driver{client: &fakeS3{listErr: boom}}, call: func(d *driver) error { _, err := d.Stat(context.Background(), "dir"); return err }},
		{name: "exists", driver: &driver{client: &fakeS3{headErr: boom}}, call: func(d *driver) error { _, err := d.Exists(context.Background(), "file"); return err }},
		{name: "list", driver: &driver{client: &fakeS3{listErr: boom}}, call: func(d *driver) error { _, err := d.List(context.Background(), ""); return err }},
		{name: "list page", driver: &driver{client: &fakeS3{listErr: boom}}, call: func(d *driver) error { _, err := d.ListPage(context.Background(), "", 0, 1); return err }},
		{name: "walk list", driver: &driver{client: &fakeS3{listErr: boom}}, call: func(d *driver) error {
			return d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil })
		}},
		{name: "copy head", driver: &driver{client: &fakeS3{headErr: boom}}, call: func(d *driver) error { return d.Copy(context.Background(), "src", "dst") }},
		{name: "copy write", driver: &driver{client: &fakeS3{headOK: true, copyErr: boom}}, call: func(d *driver) error { return d.Copy(context.Background(), "src", "dst") }},
		{name: "move stat", driver: &driver{client: &fakeS3{headErr: boom}}, call: func(d *driver) error { return d.Move(context.Background(), "src", "dst") }},
		{name: "move delete", driver: &driver{client: &fakeS3{headOK: true, getBody: "x", delErr: boom}}, call: func(d *driver) error { return d.Move(context.Background(), "src", "dst") }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.driver.bucket = "bucket"
			if err := test.call(test.driver); !errors.Is(err, boom) {
				t.Fatalf("error = %v", err)
			}
		})
	}

	d := &driver{client: &fakeS3{}, bucket: "bucket"}
	if err := d.Walk(context.Background(), "", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Walk nil callback error = %v", err)
	}
	if err := d.Walk(context.Background(), "missing", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Walk missing error = %v", err)
	}
	implicit := &driver{client: &fakeS3{listOut: &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("dir/file")}}}}, bucket: "bucket"}
	entry, err := implicit.Stat(context.Background(), "dir")
	if err != nil || !entry.IsDir {
		t.Fatalf("Stat implicit directory = %+v, %v", entry, err)
	}
}

// TestS3InternalEdgeBranches pins stream, cleanup, root-path, and collision
// behavior that cannot be reached through a successful object lifecycle.
func TestS3InternalEdgeBranches(t *testing.T) {
	d := &driver{client: &fakeS3{}, presign: fakePresign{}, bucket: "bucket", prefix: "pre"}
	for name, call := range map[string]func() error{
		"get root": func() error { _, err := d.Get(context.Background(), ""); return err },
		"url root": func() error { _, err := d.URL(context.Background(), ""); return err },
	} {
		if err := call(); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("%s error = %v", name, err)
		}
	}
	if exists, err := d.Exists(context.Background(), ""); err != nil || exists {
		t.Fatalf("Exists root = %v, %v", exists, err)
	}
	if got := d.stripPrefix("pre"); got != "" {
		t.Fatalf("stripPrefix exact prefix = %q", got)
	}

	entries := map[string]storagecore.Entry{"file": {Path: "file"}}
	addDirectoryEntry(entries, "file")
	if entries["file"].IsDir {
		t.Fatal("addDirectoryEntry replaced a colliding file")
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := copyContext(canceled, io.Discard, strings.NewReader("x")); !errors.Is(err, context.Canceled) {
		t.Fatalf("copyContext canceled error = %v", err)
	}
	writeErr := errors.New("write failed")
	if _, err := copyContext(context.Background(), failingWriter{err: writeErr}, strings.NewReader("x")); !errors.Is(err, writeErr) {
		t.Fatalf("copyContext write error = %v", err)
	}
	if _, err := copyContext(context.Background(), shortWriter{}, strings.NewReader("xy")); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("copyContext short write error = %v", err)
	}
	cleanupErr := errors.New("cleanup")
	if !errors.Is(joinCleanup(nil, cleanupErr), cleanupErr) {
		t.Fatal("joinCleanup dropped cleanup-only error")
	}
	if got := joinCleanup(writeErr, nil); !errors.Is(got, writeErr) {
		t.Fatal("joinCleanup dropped primary-only error")
	}
	if got := joinCleanup(writeErr, cleanupErr); !errors.Is(got, writeErr) || !errors.Is(got, cleanupErr) {
		t.Fatal("joinCleanup did not preserve both errors")
	}
}

// TestS3PostSDKCancellation verifies cancellation takes precedence when it is
// observed immediately after an AWS operation completes.
func TestS3PostSDKCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	d := &driver{client: &fakeS3{getBody: "data", getHook: cancel}, bucket: "bucket"}
	if _, err := d.Get(ctx, "file"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get error = %v", err)
	}
}

// TestS3ListingCancellationAndFilters covers cancellation between paged
// entries and suppression of the logical namespace marker.
func TestS3ListingCancellationAndFilters(t *testing.T) {
	t.Run("common prefix cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		client := &fakeS3{listHook: cancel, listOut: &s3.ListObjectsV2Output{
			CommonPrefixes: []types.CommonPrefix{{Prefix: aws.String("pre/dir/")}},
		}}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		if _, err := d.List(ctx, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("List prefix cancellation = %v", err)
		}
	})
	t.Run("object cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		client := &fakeS3{listHook: cancel, listOut: &s3.ListObjectsV2Output{
			Contents: []types.Object{{Key: aws.String("pre/file")}},
		}}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		if _, err := d.List(ctx, ""); !errors.Is(err, context.Canceled) {
			t.Fatalf("List object cancellation = %v", err)
		}
	})
	t.Run("logical marker filtering", func(t *testing.T) {
		client := &fakeS3{listOut: &s3.ListObjectsV2Output{
			CommonPrefixes: []types.CommonPrefix{{Prefix: aws.String("pre/")}},
			Contents:       []types.Object{{Key: aws.String("pre")}},
		}}
		d := &driver{client: client, bucket: "bucket", prefix: "pre"}
		entries, err := d.List(context.Background(), "")
		if err != nil || len(entries) != 0 {
			t.Fatalf("List marker entries = %+v, %v", entries, err)
		}
	})
	t.Run("walk cancellation and callback cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		client := &fakeS3{listHook: cancel, listOut: &s3.ListObjectsV2Output{
			Contents: []types.Object{{Key: aws.String("file")}},
		}}
		d := &driver{client: client, bucket: "bucket"}
		if err := d.Walk(ctx, "", func(storagecore.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("Walk listing cancellation = %v", err)
		}

		client.listHook = nil
		client.listOut = &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("a")}, {Key: aws.String("b")}}}
		ctx, cancel = context.WithCancel(context.Background())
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

// failingWriter returns a stable failure from Write.
type failingWriter struct{ err error }

// Write returns the configured failure without accepting bytes.
func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// shortWriter accepts fewer bytes than requested without an explicit error.
type shortWriter struct{}

// Write reports a deliberately short successful write.
func (shortWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

// TestS3MovePinsCopyAndDeletion verifies the copied object's ETag survives both provider operations.
func TestS3MovePinsCopyAndDeletion(t *testing.T) {
	client := &fakeS3{headOK: true, delErr: &smithy.GenericAPIError{Code: "PreconditionFailed"}}
	disk := &driver{client: client, bucket: "bucket", prefix: "prefix"}
	if err := disk.Move(context.Background(), "folder/source +name", "target"); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("Move = %v", err)
	}
	if len(client.copyInputs) != 1 || len(client.deleteInputs) != 1 || len(client.getInputs)+len(client.putInputs) != 0 {
		t.Fatalf("unexpected native requests: copies=%d deletes=%d reads=%d writes=%d", len(client.copyInputs), len(client.deleteInputs), len(client.getInputs), len(client.putInputs))
	}
	copy := client.copyInputs[0]
	if aws.ToString(copy.CopySource) != "bucket/prefix%2Ffolder%2Fsource%20%2Bname" ||
		aws.ToString(copy.CopySourceIfMatch) != aws.ToString(client.deleteInputs[0].IfMatch) ||
		copy.MetadataDirective != types.MetadataDirectiveCopy {
		t.Fatalf("copy or delete lost source identity: %+v", copy)
	}
}

// TestS3ListingRejectsOpaqueAliases keeps nonportable keys on the object API.
func TestS3ListingRejectsOpaqueAliases(t *testing.T) {
	client := &fakeS3{listOut: &s3.ListObjectsV2Output{
		Contents: []types.Object{{Key: aws.String("report ")}},
	}}
	disk := &driver{client: client, bucket: "bucket"}
	if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("List = %v", err)
	}
	if err := disk.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("Walk = %v", err)
	}
	client.listOut = &s3.ListObjectsV2Output{CommonPrefixes: []types.CommonPrefix{{Prefix: aws.String("directory /")}}}
	if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("List with aliased directory = %v", err)
	}
}

// TestS3CopySourceARN preserves access point addressing when server-side copy is used.
func TestS3CopySourceARN(t *testing.T) {
	arn := "arn:aws:s3:us-east-1:123456789012:accesspoint/example"
	source, err := url.PathUnescape(copySource(arn, "path/a +b"))
	if err != nil || source != arn+"/object/path/a +b" {
		t.Fatalf("copy source = %q, %v", source, err)
	}
}

// TestS3MoveGuardFailures checks the driver does not issue an unconditional mutation.
func TestS3MoveGuardFailures(t *testing.T) {
	ctx := context.Background()
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	client := &fakeS3{headByKey: map[string]*s3.HeadObjectOutput{"file": {}}}
	disk := &driver{client: client, bucket: "bucket"}
	if _, err := disk.CopyMoveFile(ctx, "file", "copy"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("Copy without ETag = %v", err)
	}
	for _, test := range []struct {
		name string
		want error
		call func() error
	}{
		{"delete file canceled", context.Canceled, func() error { return disk.DeleteMoveFile(canceled, "file", "revision") }},
		{"delete file invalid path", storagecore.ErrForbidden, func() error { return disk.DeleteMoveFile(ctx, "../file", "revision") }},
		{"delete file without ETag", storagecore.ErrForbidden, func() error { return disk.DeleteMoveFile(ctx, "file", "") }},
		{"delete directory canceled", context.Canceled, func() error { return disk.DeleteMoveDirectory(canceled, "dir") }},
		{"delete directory invalid path", storagecore.ErrForbidden, func() error { return disk.DeleteMoveDirectory(ctx, "../dir") }},
		{"delete directory root", storagecore.ErrForbidden, func() error { return disk.DeleteMoveDirectory(ctx, "") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := test.call(); !errors.Is(err, test.want) {
				t.Fatalf("error = %v, want %v", err, test.want)
			}
		})
	}
	if len(client.copyInputs)+len(client.deleteInputs) != 0 {
		t.Fatal("invalid guard reached a provider mutation")
	}
}

// TestS3IncompleteDirectoryListing checks that consumers never receive a partial directory as a success.
func TestS3IncompleteDirectoryListing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		tokens []*string
	}{
		{name: "missing continuation", tokens: []*string{nil}},
		{name: "empty continuation", tokens: []*string{aws.String("")}},
		{name: "repeated continuation", tokens: []*string{aws.String("next"), aws.String("next")}},
		{name: "continuation cycle", tokens: []*string{aws.String("first"), aws.String("second"), aws.String("first")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, operation := range []string{"List", "ListPage", "Walk"} {
				t.Run(operation, func(t *testing.T) {
					client := &fakeS3{}
					for _, token := range tc.tokens {
						client.listSeq = append(client.listSeq, &s3.ListObjectsV2Output{
							Contents:              []types.Object{{Key: aws.String("pre/file.txt"), Size: aws.Int64(1)}},
							IsTruncated:           aws.Bool(true),
							NextContinuationToken: token,
						})
					}
					disk := &driver{client: client, bucket: "bucket", prefix: "pre"}
					ctx := context.Background()
					var entries []storagecore.Entry
					var err error
					switch operation {
					case "List":
						entries, err = disk.List(ctx, "")
					case "ListPage":
						var page storagecore.ListPageResult
						page, err = disk.ListPage(ctx, "", 0, 1)
						entries = page.Entries
					case "Walk":
						err = disk.Walk(ctx, "", func(entry storagecore.Entry) error {
							entries = append(entries, entry)
							return nil
						})
					}
					if !errors.Is(err, storagecore.ErrUnsupported) || len(entries) != 0 {
						t.Fatalf("%s = %v, %v, want no entries and ErrUnsupported", operation, entries, err)
					}
					if len(client.listInputs) != len(tc.tokens) {
						t.Fatalf("list calls = %d, want %d", len(client.listInputs), len(tc.tokens))
					}
				})
			}
		})
	}
}
