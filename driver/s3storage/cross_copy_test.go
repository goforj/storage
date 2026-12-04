package s3storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/goforj/storage/storagecore"
)

// TestCopyFileFrom pins the observed source and reports when the caller can stream safely.
func TestCopyFileFrom(t *testing.T) {
	for _, tc := range []struct {
		name     string
		key      string
		dest     string
		size     int64
		etag     string
		head     int
		copy     int
		copied   bool
		wantCopy int32
		wantErr  error
	}{
		{name: "native copy", size: 9, etag: "revision", copied: true, wantCopy: 1},
		{name: "too large for a single copy", size: maxSingleCopySize + 1, etag: "revision"},
		{name: "missing etag", size: 9},
		{name: "same object", dest: "same", size: 9, etag: "revision", copied: true},
		{name: "different credentials", key: "different", size: 9, etag: "revision"},
		{name: "head rejected", head: http.StatusForbidden},
		{name: "source missing", head: http.StatusNotFound, wantErr: storagecore.ErrNotFound},
		{name: "native copy rejected", size: 9, etag: "revision", copy: http.StatusForbidden, wantCopy: 1},
		{name: "revision changed", size: 9, etag: "revision", copy: http.StatusPreconditionFailed, wantCopy: 1, wantErr: storagecore.ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var copies atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodHead && r.URL.Path == "/incoming/scope/file.txt":
					if tc.head != 0 {
						w.WriteHeader(tc.head)
						return
					}
					w.Header().Set("Content-Length", strconv.FormatInt(tc.size, 10))
					w.Header().Set("x-amz-version-id", "version+1")
					if tc.etag != "" {
						w.Header().Set("ETag", strconv.Quote(tc.etag))
					}
				case r.Method == http.MethodPut && r.URL.Path == "/archive/copies/archive.txt":
					copies.Add(1)
					if r.Header.Get("x-amz-copy-source") != "incoming/scope%2Ffile.txt?versionId=version%2B1" ||
						r.Header.Get("x-amz-copy-source-if-match") != strconv.Quote(tc.etag) {
						t.Error("copy lost the source path or revision")
					}
					if tc.copy != 0 {
						w.WriteHeader(tc.copy)
						return
					}
					_, _ = io.WriteString(w, "<CopyObjectResult><ETag>copied</ETag></CopyObjectResult>")
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()

			cfg := Config{Endpoint: server.URL, UsePathStyle: true, Region: "us-east-1",
				Bucket: "incoming", Prefix: "scope", AccessKeyID: "fixture", SecretAccessKey: "fixture"}
			src, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			target := "archive.txt"
			if tc.dest == "same" {
				target = "file.txt"
			} else {
				cfg.Bucket, cfg.Prefix = "archive", "copies"
			}
			if tc.key != "" {
				cfg.AccessKeyID = tc.key
			}
			dst, err := New(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			got, err := dst.(*driver).CopyFileFrom(t.Context(), src, "file.txt", target)
			if got != tc.copied || !errors.Is(err, tc.wantErr) || copies.Load() != tc.wantCopy {
				t.Fatalf("copy = %v, %v, requests = %d", got, err, copies.Load())
			}
		})
	}
}

// TestCopyFileFromValidatesArguments keeps invalid paths from reaching the provider.
func TestCopyFileFromValidatesArguments(t *testing.T) {
	cfg := Config{Region: "us-east-1", Bucket: "fixture", AccessKeyID: "fixture", SecretAccessKey: "fixture"}
	disk, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	copier := disk.(*driver)
	for i, paths := range [][2]string{{"", "file"}, {"file", "../outside"}} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			if copied, err := copier.CopyFileFrom(t.Context(), disk, paths[0], paths[1]); copied || !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("copy = %v, %v", copied, err)
			}
		})
	}
	if copied, err := copier.CopyFileFrom(t.Context(), &stubCopySource{}, "file", "file"); copied || err != nil {
		t.Fatalf("non-S3 copy = %v, %v", copied, err)
	}
}

type stubCopySource struct{ storagecore.Storage }

// TestCopyCredentialsRejectsIncompatibleClients verifies the native path preserves endpoint and principal isolation.
func TestCopyCredentialsRejectsIncompatibleClients(t *testing.T) {
	credentials := aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test", SessionToken: "token"}, nil
	})
	base := s3.Options{Region: "us-east-1", Credentials: credentials}
	dst := &driver{client: s3.New(base), bucket: "target"}
	for _, test := range []struct {
		name   string
		change func(*driver, *s3.Options)
	}{
		{name: "different endpoint", change: func(source *driver, _ *s3.Options) { source.endpoint = "http://another.example" }},
		{name: "access point", change: func(source *driver, _ *s3.Options) { source.bucket = "arn:aws:s3:accesspoint" }},
		{name: "different region", change: func(_ *driver, options *s3.Options) { options.Region = "us-west-2" }},
		{name: "missing credential provider", change: func(_ *driver, options *s3.Options) { options.Credentials = nil }},
		{name: "different session", change: func(_ *driver, options *s3.Options) {
			options.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test", SessionToken: "other"}, nil
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := &driver{bucket: "source"}
			options := base
			test.change(source, &options)
			source.client = s3.New(options)
			if _, ok := dst.copyCredentials(t.Context(), source); ok {
				t.Fatal("incompatible disk was eligible for a native copy")
			}
		})
	}

	failed := base
	failed.Credentials = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{}, errors.New("credentials unavailable")
	})
	if _, ok := (&driver{client: s3.New(failed), bucket: "target"}).copyCredentials(t.Context(), dst); ok {
		t.Fatal("native copy accepted unavailable destination credentials")
	}
}
