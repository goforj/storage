package azureblobstorage

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/goforj/storage/storagecore"
)

// TestConfiguration checks the two credential modes and canceled setup.
func TestConfiguration(t *testing.T) {
	for _, cfg := range []Config{
		{Container: "Invalid", AccountURL: "https://example.blob.core.windows.net"},
		{Container: "backups"},
		{Container: "backups", AccountURL: "https://example.blob.core.windows.net", ConnectionString: "example"},
		{Container: "backups", AccountURL: "http://example.blob.core.windows.net"},
		{Container: "backups", AccountURL: "https://example.blob.core.windows.net/?credential=example"},
		{Container: "backups", ConnectionString: "invalid"},
		{Container: "backups", Prefix: "../escape", AccountURL: "https://example.blob.core.windows.net"},
	} {
		if _, err := New(context.Background(), cfg); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("New(%+v) error = %v", cfg, err)
		}
	}
	cfg := Config{Container: "backups", AccountURL: "https://example.blob.core.windows.net", Prefix: "nightly"}
	factory, ok := storagecore.LookupDriver(cfg.DriverName())
	if !ok {
		t.Fatal("azureblob driver was not registered")
	}
	disk, err := factory(context.Background(), cfg.ResolvedConfig())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := disk.URL(context.Background(), "object"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("URL without an account key = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := factory(ctx, cfg.ResolvedConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled setup = %v", err)
	}
}

// TestValidation prevents invalid keys and roots from producing network requests.
func TestValidation(t *testing.T) {
	disk := &driver{}
	for _, run := range []func() error{
		func() error { return disk.Put(context.Background(), "/", nil) },
		func() error { return disk.Copy(context.Background(), "source", "../escaped") },
		func() error { return disk.Move(context.Background(), "/", "target") },
		func() error { return disk.Delete(context.Background(), "/") },
		func() error { _, err := disk.OpenObject(nil, "", storagecore.OpenObjectOptions{}); return err },
		func() error {
			_, err := disk.PutObject(nil, "object", nil, storagecore.PutObjectOptions{})
			return err
		},
		func() error {
			_, err := disk.PutObject(nil, "object", strings.NewReader(""), storagecore.PutObjectOptions{Size: -1})
			return err
		},
		func() error {
			return disk.WalkObjects(nil, "\x00", func(storagecore.ObjectInfo) error { return nil })
		},
	} {
		if err := run(); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid input error = %v", err)
		}
	}
	if _, err := disk.objectKey("..", false); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("standalone opaque dot segment error = %v", err)
	}
	if entry, err := disk.Stat(context.Background(), "/"); err != nil || !entry.IsDir || entry.Path != "" {
		t.Fatalf("root stat = %+v, %v", entry, err)
	}
}

// TestExactReader verifies that the declared size is checked before EOF.
func TestExactReader(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		size        int64
		wantErr     error
	}{
		{name: "empty"},
		{name: "exact", input: "abcd", size: 4},
		{name: "short", input: "abc", size: 4, wantErr: io.ErrUnexpectedEOF},
		{name: "long", input: "abcde", size: 4, wantErr: storagecore.ErrForbidden},
		{name: "extra for empty", input: "a", wantErr: storagecore.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &exactReader{ctx: context.Background(), reader: io.LimitedReader{R: strings.NewReader(tc.input), N: tc.size}}
			if data, err := io.ReadAll(body); !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && string(data) != tc.input) {
				t.Fatalf("read = %q, %v", data, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (&exactReader{ctx: ctx}).Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled stream = %v", err)
	}
}

// TestConditionalDelete verifies that a stale source revision is rejected.
func TestConditionalDelete(t *testing.T) {
	requests := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r
		w.Header().Set("x-ms-error-code", "ConditionNotMet")
		w.WriteHeader(http.StatusPreconditionFailed)
	}))
	defer server.Close()
	disk, err := New(context.Background(), Config{
		Container: "backups", Prefix: "scope", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.(*driver).DeleteMoveFile(context.Background(), "source", `"etag"`); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("delete error = %v", err)
	}
	if err := disk.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	request := <-requests
	if request.Method != http.MethodDelete || request.URL.Path != "/backups/scope/source" || request.Header.Get("If-Match") != `"etag"` {
		t.Fatalf("request = %s %s, If-Match %q", request.Method, request.URL.Path, request.Header.Get("If-Match"))
	}
}

// TestListingAndErrors checks path aliases and service error identity.
func TestListingAndErrors(t *testing.T) {
	entries := map[string]storagecore.Entry{}
	for _, key := range []string{"outside/file", "scope/.", "scope/a/b", "scope/"} {
		if err := addChild(entries, "scope/", "", key, 0, false); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("addChild(%q) = %v", key, err)
		}
	}
	for status, want := range map[int]error{
		401: storagecore.ErrForbidden, 403: storagecore.ErrForbidden,
		404: storagecore.ErrNotFound, 409: storagecore.ErrConflict, 412: storagecore.ErrConflict,
	} {
		cause := &azcore.ResponseError{StatusCode: status}
		if err := wrapError(cause); !errors.Is(err, want) || !errors.Is(err, cause) {
			t.Fatalf("HTTP %d: %v", status, err)
		}
	}
}

// TestVersionedDownload forwards the pinned revision and ETag to Azure.
func TestVersionedDownload(t *testing.T) {
	req := make(chan *http.Request, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req <- r
		w.Header().Set("Content-Length", "3")
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("x-ms-version-id", "revision")
		_, _ = io.WriteString(w, "abc")
	}))
	defer server.Close()
	disk, err := New(context.Background(), Config{Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example"})
	if err != nil {
		t.Fatal(err)
	}
	objects, err := storagecore.Objects(disk)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := objects.OpenObject(context.Background(), "foo", storagecore.OpenObjectOptions{Version: "revision", IfMatch: `"etag"`})
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(reader)
	if err := errors.Join(readErr, reader.Close()); err != nil || string(data) != "abc" || reader.Info.Version != "revision" {
		t.Fatalf("versioned download = %q, %+v, %v", data, reader.Info, err)
	}
	call := <-req
	if call.URL.Query().Get("versionid") != "revision" || call.Header.Get("If-Match") != `"etag"` {
		t.Fatalf("versioned download request = %s, If-Match %q", call.URL, call.Header.Get("If-Match"))
	}
	if _, err := disk.URL(context.Background(), "foo"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("URL with SAS-only credentials = %v", err)
	}
}

// TestObjectStreamingValidation rejects canceled operations and ambiguous metadata before I/O.
func TestObjectStreamingValidation(t *testing.T) {
	disk := &driver{}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, run := range []func() error{
		func() error {
			_, err := disk.OpenObject(canceled, "key", storagecore.OpenObjectOptions{})
			return err
		},
		func() error {
			_, err := disk.PutObject(canceled, "key", strings.NewReader(""), storagecore.PutObjectOptions{})
			return err
		},
		func() error {
			return disk.WalkObjects(canceled, "", func(storagecore.ObjectInfo) error { return nil })
		},
	} {
		if err := run(); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled stream operation error = %v", err)
		}
	}

	cases := []struct {
		name string
		opts storagecore.PutObjectOptions
	}{
		{name: "\x00"},
		{name: "key", opts: storagecore.PutObjectOptions{
			Metadata: storagecore.ObjectMetadata{Values: map[string]string{"Owner": "first", "owner": "second"}},
		}},
	}
	for _, tc := range cases {
		if _, err := disk.PutObject(context.Background(), tc.name, strings.NewReader(""), tc.opts); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid stream input error = %v", err)
		}
	}
}

// TestPermissionErrors checks that failed metadata and listing requests remain distinguishable from missing blobs.
func TestPermissionErrors(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/unlisted") {
			w.Header().Set("x-ms-error-code", "BlobNotFound")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("x-ms-error-code", "AuthorizationPermissionMismatch")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	disk, err := New(context.Background(), Config{Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example"})
	if err != nil {
		t.Fatal(err)
	}
	objects, err := storagecore.Objects(disk)
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []func() error{
		func() error { _, err := disk.Stat(context.Background(), "hidden"); return err },
		func() error { _, err := disk.Stat(context.Background(), "unlisted"); return err },
		func() error { return disk.MakeDir(context.Background(), "hidden") },
		func() error { return disk.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }) },
		func() error {
			return objects.WalkObjects(context.Background(), "", func(storagecore.ObjectInfo) error { return nil })
		},
	} {
		if err := check(); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("permission failure returned %v", err)
		}
	}
}

// TestListRejectsNonportableNames detects object keys that cannot round-trip through Storage paths.
func TestListRejectsNonportableNames(t *testing.T) {
	for _, listing := range []string{
		`<BlobPrefix><Name>scope/./</Name></BlobPrefix>`,
		`<Blob><Name>scope/../../outside</Name><Properties><Content-Length>3</Content-Length></Properties></Blob>`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/xml")
			_, _ = io.WriteString(w, "<EnumerationResults><Blobs>"+listing+"</Blobs></EnumerationResults>")
		}))
		t.Cleanup(server.Close)
		disk, err := New(context.Background(), Config{
			Container: "backups", Prefix: "scope", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("nonportable name returned %v", err)
		}
	}
}

// TestUploadBlockSize covers rounding, block count boundaries, and overflow inputs.
func TestUploadBlockSize(t *testing.T) {
	const mib = int64(1 << 20)
	for _, tc := range []struct {
		name string
		size int64
		want int64
	}{
		{name: "empty", want: 4 * mib},
		{name: "small", size: 1, want: 4 * mib},
		{name: "four MiB boundary", size: 4 * mib * 50000, want: 4 * mib},
		{name: "above four MiB boundary", size: 4*mib*50000 + 1, want: 5 * mib},
		{name: "five MiB boundary", size: 5 * mib * 50000, want: 5 * mib},
		{name: "above five MiB boundary", size: 5*mib*50000 + 1, want: 6 * mib},
		{name: "below maximum", size: 64*mib*50000 - 1, want: 64 * mib},
		{name: "maximum", size: 64 * mib * 50000, want: 64 * mib},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := uploadBlockSize(tc.size)
			if err != nil || got != tc.want {
				t.Fatalf("uploadBlockSize(%d) = %d, %v; want %d", tc.size, got, err, tc.want)
			}
			if (tc.size+got-1)/got > 50000 {
				t.Fatalf("size %d needs more than 50,000 blocks of %d bytes", tc.size, got)
			}
		})
	}
	for _, size := range []int64{-1, 64*mib*50000 + 1, math.MaxInt64} {
		if _, err := uploadBlockSize(size); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("uploadBlockSize(%d) error = %v", size, err)
		}
	}
}

// TestOversizedUploadDoesNotRead verifies rejection before accessing the stream or client.
func TestOversizedUploadDoesNotRead(t *testing.T) {
	for _, size := range []int64{64*(1<<20)*50000 + 1, math.MaxInt64} {
		body := strings.NewReader("untouched")
		_, err := (&driver{}).PutObject(context.Background(), "object", body, storagecore.PutObjectOptions{Size: size})
		if !errors.Is(err, storagecore.ErrForbidden) || body.Len() != len("untouched") {
			t.Fatalf("size %d: error = %v, unread bytes = %d", size, err, body.Len())
		}
	}
}

// TestMoveListingValidatesProviderPages checks the move-specific traversal before it can copy files.
func TestMoveListingValidatesProviderPages(t *testing.T) {
	const properties = "<Properties><Content-Length>0</Content-Length></Properties>"
	const metadata = "<Metadata><goforj_directory>true</goforj_directory></Metadata>"
	const file = "<Blob><Name>scope/tree/file</Name></Blob>"
	const rootMarker = "<Blob><Name>scope/tree/</Name>" + properties + metadata + "</Blob>"
	const nestedFile = "<Blob><Name>scope/tree/nested/file</Name></Blob>"
	const nestedMarker = "<Blob><Name>scope/tree/nested/</Name>" + properties + metadata + "</Blob>"
	stop := errors.New("stop visiting entries")
	for _, test := range []struct {
		name     string
		blobs    string
		status   int
		visitErr error
		want     error
	}{
		{name: "missing segment"},
		{name: "explicit root and inferred directory", blobs: rootMarker + nestedFile + nestedMarker},
		{name: "listing forbidden", status: http.StatusForbidden, want: storagecore.ErrForbidden},
		{name: "outside source", blobs: "<Blob><Name>elsewhere/file</Name></Blob>", want: storagecore.ErrUnsupported},
		{name: "empty path component", blobs: "<Blob><Name>scope/tree//</Name>" + properties + metadata + "</Blob>", want: storagecore.ErrUnsupported},
		{name: "nonportable key", blobs: "<Blob><Name>scope/tree/nested//file</Name></Blob>", want: storagecore.ErrUnsupported},
		{name: "marker without properties", blobs: "<Blob><Name>scope/tree/dir/</Name>" + metadata + "</Blob>", want: storagecore.ErrConflict},
		{name: "callback failure", blobs: file, visitErr: stop, want: stop},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("prefix") != "scope/tree/" || r.URL.Query().Get("include") != "metadata" {
					t.Errorf("unexpected listing query %s", r.URL.RawQuery)
				}
				if test.status != 0 {
					w.WriteHeader(test.status)
					return
				}
				segment := ""
				if test.blobs != "" {
					segment = "<Blobs>" + test.blobs + "</Blobs>"
				}
				_, _ = io.WriteString(w, "<EnumerationResults>"+segment+"</EnumerationResults>")
			}))
			defer server.Close()
			disk, err := New(t.Context(), Config{
				Container: "backups", Prefix: "scope", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			err = (azureMoveTree{disk.(*driver)}).Walk(t.Context(), "tree", func(storagecore.Entry) error {
				return test.visitErr
			})
			if !errors.Is(err, test.want) {
				t.Fatalf("Walk = %v, want %v", err, test.want)
			}
		})
	}
}
