//go:build integration

package all

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/ftpstorage"
	"github.com/goforj/storage/driver/gcsstorage"
	"github.com/goforj/storage/driver/localstorage"
	"github.com/goforj/storage/driver/memorystorage"
	"github.com/goforj/storage/driver/rclonestorage"
	"github.com/goforj/storage/driver/redisstorage"
	"github.com/goforj/storage/driver/s3storage"
	"github.com/goforj/storage/driver/sftpstorage"
	"github.com/goforj/storage/storagecore"
	"github.com/goforj/storage/storagetest"
	"github.com/goftp/server"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

type storageFactory struct {
	name string
	new  func(t *testing.T) (storage.Storage, func())
}

// TestStorageContract_AllDrivers ensures every selected backend honors the same portable storage contract.
func TestStorageContract_AllDrivers(t *testing.T) {
	fixtures := integrationFixtures(t)

	if len(fixtures) == 0 {
		t.Skip("no integration drivers selected")
	}

	for _, fx := range fixtures {
		fx := fx
		t.Run(fx.name, func(t *testing.T) {
			store, cleanup := fx.new(t)
			t.Cleanup(cleanup)
			storagetest.RunStorageContractTests(t, store)
			verifyWalk(t, store)
			switch fx.name {
			case "local", "memory", "s3", "gcs", "azureblob":
				verifyBoundedReads(t, store, true)
			default:
				verifyBoundedReads(t, store, false)
			}
			if fx.name == "gcs" || fx.name == "azureblob" {
				verifyCloudStreamWrites(t, store)
			}
			if fx.name == "s3" {
				verifyCursorListing(t, store)
				verifyS3Transfers(t, store)
				verifyS3EntryMutations(t, store)
			}
		})
	}
}

// verifyBoundedReads checks the shared limit regardless of the driver's transfer method.
func verifyBoundedReads(t *testing.T, disk storage.Storage, canWriteStream bool) {
	t.Helper()
	ctx := t.Context()
	const path = "stream/report.txt"
	const contents = "streamed"
	var err error
	if canWriteStream {
		err = storage.WriteStream(ctx, disk, path, strings.NewReader(contents))
	} else {
		err = disk.Put(ctx, path, []byte(contents))
	}
	if err != nil {
		t.Fatal(err)
	}
	if got, err := storage.GetWithLimit(ctx, disk, path, int64(len(contents))); err != nil || string(got) != contents {
		t.Fatalf("GetWithLimit = %q, %v", got, err)
	}
	if got, err := storage.GetWithLimit(ctx, disk, path, 1); got != nil || !errors.Is(err, storage.ErrTooLarge) {
		t.Fatalf("GetWithLimit overflow = %q, %v", got, err)
	}
	if got, err := storage.GetWithLimit(ctx, disk, path, int64(len(contents))); err != nil || string(got) != contents {
		t.Fatalf("GetWithLimit after overflow = %q, %v", got, err)
	}
	if err := disk.Put(ctx, "stream/empty.txt", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := storage.GetWithLimit(ctx, disk, "stream/empty.txt", 0); err != nil || len(got) != 0 {
		t.Fatalf("GetWithLimit empty file = %q, %v", got, err)
	}
	if _, err := storage.GetWithLimit(ctx, disk, "stream/missing.txt", 0); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("GetWithLimit missing file = %v", err)
	}

}

// verifyCloudStreamWrites checks cross-disk copying and preservation of an object after a bad source read.
func verifyCloudStreamWrites(t *testing.T, disk storage.Storage) {
	t.Helper()
	ctx := t.Context()
	const path = "cloud-stream/report.csv"
	local, err := storage.Build(ctx, localstorage.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = local.Close() })

	source := strings.NewReader(strings.Repeat("total,42\n", 600_000))
	want := sha256.New()
	if err := storage.WriteStream(ctx, local, path, io.TeeReader(source, want)); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, path, []byte("old data")); err != nil {
		t.Fatal(err)
	}
	reader, err := storage.ReadStream(ctx, local, path)
	if err != nil {
		t.Fatal(err)
	}
	readErr := errors.New("source failed after first chunk")
	uploadErr := storage.WriteStream(ctx, disk, path, io.MultiReader(reader, iotest.ErrReader(readErr)))
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(uploadErr, readErr) {
		t.Fatalf("upload error = %v, want source error", uploadErr)
	}
	storagetest.AssertContents(t, disk, path, []byte("old data"))

	if err := storage.CopyFile(ctx, local, path, disk, path); err != nil {
		t.Fatal(err)
	}
	gotReader, err := storage.ReadStream(ctx, disk, path)
	if err != nil {
		t.Fatal(err)
	}
	got := sha256.New()
	_, err = io.Copy(got, gotReader)
	if err := errors.Join(err, gotReader.Close()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatal("cloud copy did not preserve the source bytes")
	}
}

// verifyS3EntryMutations checks exact-kind file and folder mutations against RustFS.
func verifyS3EntryMutations(t *testing.T, disk storage.Storage) {
	t.Helper()
	ctx := t.Context()
	put := func(path, body string) {
		t.Helper()
		if err := disk.Put(ctx, path, []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	put("typed/shared", "file")
	put("typed/shared/child", "folder child")
	if err := storage.MoveEntry(ctx, disk, storage.Entry{Path: "typed/shared", IsDir: true}, "typed/renamed"); err != nil {
		t.Fatal(err)
	}
	storagetest.AssertContents(t, disk, "typed/shared", []byte("file"))
	storagetest.AssertContents(t, disk, "typed/renamed/child", []byte("folder child"))
	storagetest.AssertMissing(t, disk, "typed/shared/child")
	put("typed/renamed", "independent file")
	if err := storage.MoveEntry(ctx, disk, storage.Entry{Path: "typed/renamed"}, "typed/renamed-file"); err != nil {
		t.Fatal(err)
	}
	storagetest.AssertContents(t, disk, "typed/renamed-file", []byte("independent file"))
	storagetest.AssertContents(t, disk, "typed/renamed/child", []byte("folder child"))

	if err := disk.MakeDir(ctx, "typed/shared"); err != nil {
		t.Fatal(err)
	}
	if err := disk.MakeDir(ctx, "typed/shared"); err != nil {
		t.Fatalf("repeating MakeDir on an empty marker: %v", err)
	}
	if err := storage.DeleteEntry(ctx, disk, storage.Entry{Path: "typed/shared", IsDir: true}); err != nil {
		t.Fatal(err)
	}
	storagetest.AssertContents(t, disk, "typed/shared", []byte("file"))
	if err := storage.MoveEntry(ctx, disk, storage.Entry{Path: "typed/shared", IsDir: true}, "typed/unused"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("marker still present or unexpected error: %v", err)
	}

	put("typed/renamed", "replacement file")
	if err := storage.DeleteEntry(ctx, disk, storage.Entry{Path: "typed/renamed"}); err != nil {
		t.Fatal(err)
	}
	storagetest.AssertMissing(t, disk, "typed/renamed")
	storagetest.AssertContents(t, disk, "typed/renamed/child", []byte("folder child"))

	put("typed/collision/leaf", "nested file")
	put("typed/collision/leaf/child", "nested folder")
	if err := storage.MoveEntry(ctx, disk, storage.Entry{Path: "typed/collision", IsDir: true}, "typed/nested"); err != nil {
		t.Fatal(err)
	}
	storagetest.AssertContents(t, disk, "typed/nested/leaf", []byte("nested file"))
	storagetest.AssertContents(t, disk, "typed/nested/leaf/child", []byte("nested folder"))
	storagetest.AssertMissing(t, disk, "typed/collision/leaf")
	storagetest.AssertMissing(t, disk, "typed/collision/leaf/child")

	objects, err := storage.Objects(disk)
	if err != nil {
		t.Fatal(err)
	}
	const payload = "object data"
	const rawKey = "typed/payload/"
	_, err = objects.PutObject(ctx, rawKey, strings.NewReader(payload), storagecore.PutObjectOptions{Size: int64(len(payload))})
	if err != nil {
		t.Fatal(err)
	}
	entry := storage.Entry{Path: "typed/payload", IsDir: true}
	if err := storage.DeleteEntry(ctx, disk, entry); !errors.Is(err, storage.ErrUnsupported) {
		t.Fatalf("deleting a trailing-slash object as a directory returned %v", err)
	}
	if err := storage.MoveEntry(ctx, disk, entry, "typed/payload-moved"); !errors.Is(err, storage.ErrUnsupported) {
		t.Fatalf("moving a trailing-slash object as a directory returned %v", err)
	}
	put("typed/payload/child.txt", "keep this child")
	if err := disk.Move(ctx, "typed/payload", "typed/payload-moved"); !errors.Is(err, storage.ErrUnsupported) {
		t.Fatalf("path-based move returned %v, want ErrUnsupported", err)
	}
	storagetest.AssertContents(t, disk, "typed/payload/child.txt", []byte("keep this child"))
	if err := disk.MakeDir(ctx, "typed/payload"); !errors.Is(err, storage.ErrConflict) {
		t.Errorf("creating a directory over a trailing-slash object returned %v, want ErrConflict", err)
	}
	original, err := objects.OpenObject(ctx, rawKey, storagecore.OpenObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(original)
	if err := errors.Join(readErr, original.Close()); err != nil || string(data) != payload {
		t.Fatalf("original trailing-slash object = %q, %v", data, err)
	}
	if _, err := disk.Stat(ctx, "typed/payload-moved"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("unexpected move destination: %v", err)
	}
}

// verifyS3Transfers exercises a multipart copy and signed GET and PUT against RustFS.
func verifyS3Transfers(t *testing.T, disk storage.Storage) {
	t.Helper()
	ctx := t.Context()
	local, err := storage.Build(ctx, localstorage.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := local.Close(); err != nil {
			t.Error(err)
		}
	})

	const path = "transfers/report.csv"
	source := strings.NewReader(strings.Repeat("total,42\n", 2_000_000))
	want := sha256.New()
	if err := storage.WriteStream(ctx, local, path, io.TeeReader(source, want)); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, path, []byte("old data")); err != nil {
		t.Fatal(err)
	}
	reader, err := storage.ReadStream(ctx, local, path)
	if err != nil {
		t.Fatal(err)
	}
	broken := errors.New("source stopped")
	failedCopy := storage.WriteStream(ctx, disk, path, io.MultiReader(reader, iotest.ErrReader(broken)))
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(failedCopy, broken) {
		t.Fatalf("upload: %v, want source error", failedCopy)
	}
	storagetest.AssertContents(t, disk, path, []byte("old data"))
	if err := storage.CopyFile(ctx, local, path, disk, path); err != nil {
		t.Fatal(err)
	}
	storagetest.AssertExists(t, local, path)

	download, err := storage.SignDownload(ctx, disk, path, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got := sha256.New()
	runSignedRequest(t, download, nil, got)
	if !slices.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatal("signed download did not return the copied bytes")
	}

	upload, err := storage.SignUpload(ctx, disk, "transfers/new.csv", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	runSignedRequest(t, upload, strings.NewReader("total,43\n"), io.Discard)
	storagetest.AssertContents(t, disk, "transfers/new.csv", []byte("total,43\n"))
}

// runSignedRequest sends the request as a client without storage credentials.
func runSignedRequest(t *testing.T, signed storage.SignedRequest, body io.Reader, dst io.Writer) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), signed.Method, signed.URL, body)
	if err != nil {
		t.Fatal("invalid signed request")
	}
	req.Header = signed.Header.Clone()
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("signed %s request failed", signed.Method)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("signed %s returned HTTP %d", signed.Method, resp.StatusCode)
	}
	if _, err := io.Copy(dst, resp.Body); err != nil {
		t.Fatal(err)
	}
}

// verifyCursorListing checks continuation and directory grouping against the RustFS fixture.
func verifyCursorListing(t *testing.T, disk storage.Storage) {
	t.Helper()
	ctx := t.Context()
	pager, ok := disk.(storage.CursorStorage)
	if !ok {
		t.Fatal("S3 disk does not expose cursor listing")
	}
	const path = "cursor-contract"
	if err := disk.MakeDir(ctx, path); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{path + "/a.txt", path + "/folder/b.txt"} {
		if err := disk.Put(ctx, key, []byte("x")); err != nil {
			t.Fatal(err)
		}
	}

	var entries []storage.Entry
	cursor := ""
	for range 5 {
		page, err := pager.ListCursorPage(ctx, path, cursor, 1)
		if err != nil || len(page.Entries) > 1 {
			t.Fatalf("cursor page = %+v, %v", page, err)
		}
		entries = append(entries, page.Entries...)
		cursor = page.NextCursor
		if cursor == "" {
			want := []storage.Entry{{Path: path + "/a.txt", Size: 1}, {Path: path + "/folder", IsDir: true}}
			if !slices.Equal(entries, want) {
				t.Fatalf("listed %+v, want %+v", entries, want)
			}
			return
		}
	}
	t.Fatal("listing did not finish")
}

// TestOperationCancellation_AllDrivers ensures a pre-canceled scope prevents backend I/O consistently.
func TestOperationCancellation_AllDrivers(t *testing.T) {
	fixtures := integrationFixtures(t)
	if len(fixtures) == 0 {
		t.Skip("no integration drivers selected")
	}

	for _, fx := range fixtures {
		fx := fx
		t.Run(fx.name, func(t *testing.T) {
			store, cleanup := fx.new(t)
			t.Cleanup(cleanup)

			canceled, cancel := context.WithCancel(context.Background())
			cancel()

			if _, err := store.Get(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
				t.Fatalf("Get error = %v, want context.Canceled", err)
			}
			if err := store.Put(canceled, "ctx/file.txt", []byte("x")); !errors.Is(err, context.Canceled) {
				t.Fatalf("Put error = %v, want context.Canceled", err)
			}
			if _, err := store.Exists(canceled, "ctx/file.txt"); !errors.Is(err, context.Canceled) {
				t.Fatalf("Exists error = %v, want context.Canceled", err)
			}
			if _, err := store.List(canceled, "ctx"); !errors.Is(err, context.Canceled) {
				t.Fatalf("List error = %v, want context.Canceled", err)
			}
		})
	}
}

// integrationFixtures builds each selected backend so one contract suite exercises transport-specific implementations.
func integrationFixtures(t *testing.T) []storageFactory {
	t.Helper()

	var fixtures []storageFactory

	if integrationDriverEnabled("googledrive") {
		fixtures = append(fixtures, storageFactory{name: "googledrive", new: newGoogleDriveFixture})
	}
	if integrationDriverEnabled("onedrive") {
		fixtures = append(fixtures, storageFactory{name: "onedrive", new: newOneDriveFixture})
	}
	if integrationDriverEnabled("webdav") {
		fixtures = append(fixtures, storageFactory{name: "webdav", new: newWebDAVFixture})
	}

	if integrationDriverEnabled("azureblob") {
		fixtures = append(fixtures, storageFactory{name: "azureblob", new: newAzureFixture})
	}
	if integrationDriverEnabled("smb") {
		fixtures = append(fixtures, storageFactory{name: "smb", new: newSMBFixture})
	}

	if integrationDriverEnabled("local") {
		fixtures = append(fixtures, storageFactory{
			name: "local",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				store, err := storage.Build(context.Background(), localstorage.Config{Root: t.TempDir(), Prefix: "itest"})
				if err != nil {
					t.Fatalf("build local storage: %v", err)
				}
				return store, func() {}
			},
		})
	}

	if integrationDriverEnabled("memory") {
		fixtures = append(fixtures, storageFactory{
			name: "memory",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				store, err := storage.Build(context.Background(), memorystorage.Config{Prefix: "itest"})
				if err != nil {
					t.Fatalf("build memory storage: %v", err)
				}
				return store, func() {}
			},
		})
	}

	if integrationDriverEnabled("gcs") {
		fixtures = append(fixtures, storageFactory{
			name: "gcs",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				host := "127.0.0.1"
				port := uint16(pickPort(t))
				server, err := fakestorage.NewServerWithOptions(fakestorage.Options{
					Scheme:     "http",
					Host:       host,
					Port:       port,
					PublicHost: fmt.Sprintf("%s:%d", host, port),
				})
				if err != nil {
					t.Fatalf("start fake gcs server: %v", err)
				}
				server.CreateBucketWithOpts(fakestorage.CreateBucketOpts{Name: "storage-itest"})
				store, err := storage.Build(context.Background(), gcsstorage.Config{
					Bucket:   "storage-itest",
					Endpoint: server.URL(),
					Prefix:   "itest",
				})
				if err != nil {
					server.Stop()
					t.Fatalf("build gcs storage: %v", err)
				}
				return store, func() {
					server.Stop()
				}
			},
		})
	}

	if integrationDriverEnabled("redis") {
		fixtures = append(fixtures, storageFactory{
			name: "redis",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				ctx := context.Background()
				container, addr := startRedisContainer(t, ctx)
				store, err := storage.Build(ctx, redisstorage.Config{
					Addr:   addr,
					Prefix: "itest",
				})
				if err != nil {
					shutdownContainer(t, container)
					t.Fatalf("build redis storage: %v", err)
				}
				return store, func() {
					_ = store.Close()
					shutdownContainer(t, container)
				}
			},
		})
	}

	if integrationDriverEnabled("rclone_local") || integrationDriverEnabled("rclone") {
		fixtures = append(fixtures, storageFactory{
			name: "rclone_local",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				root := t.TempDir()
				conf, err := rclonestorage.RenderLocal(rclonestorage.LocalRemote{Name: "localdisk"})
				if err != nil {
					t.Fatalf("render rclone local config: %v", err)
				}
				store, err := storage.Build(context.Background(), rclonestorage.Config{
					Remote:           "localdisk:" + root,
					Prefix:           "itest",
					RcloneConfigData: conf,
				})
				if err != nil {
					t.Fatalf("build rclone local storage: %v", err)
				}
				return store, func() {}
			},
		})
	}

	if integrationDriverEnabled("ftp") {
		fixtures = append(fixtures, storageFactory{
			name: "ftp",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				host := "127.0.0.1"
				root := t.TempDir()
				port := pickPort(t)
				srv := startEmbeddedFTPServer(t, host, port, root)
				store, err := storage.Build(context.Background(), ftpstorage.Config{
					Host:     host,
					Port:     port,
					User:     "ftpuser",
					Password: "ftppass",
					Prefix:   "integration/itest",
				})
				if err != nil {
					_ = srv.Shutdown()
					t.Fatalf("build ftp storage: %v", err)
				}
				return store, func() {
					_ = srv.Shutdown()
				}
			},
		})
	}

	if integrationDriverEnabled("s3") {
		fixtures = append(fixtures, storageFactory{
			name: "s3",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				ctx := context.Background()
				container, endpoint := startRustFSContainer(t, ctx)
				ready, cancel := context.WithTimeout(ctx, 35*time.Second)
				defer cancel()
				if err := waitForRustFSBucket(ready, func(ctx context.Context) error {
					return storagetest.EnsureS3Bucket(ctx, endpoint, "us-east-1", "storage-test", "storage-test-password", "storage-itest")
				}); err != nil {
					shutdownContainer(t, container)
					t.Fatalf("create RustFS bucket: %v", err)
				}
				store, err := storage.Build(ctx, s3storage.Config{
					Bucket:          "storage-itest",
					Region:          "us-east-1",
					Endpoint:        endpoint,
					AccessKeyID:     "storage-test",
					SecretAccessKey: "storage-test-password",
					UsePathStyle:    true,
					Prefix:          "itest",
				})
				if err != nil {
					shutdownContainer(t, container)
					t.Fatalf("build s3 storage: %v", err)
				}
				return store, func() {
					shutdownContainer(t, container)
				}
			},
		})
	}

	if integrationDriverEnabled("sftp") {
		fixtures = append(fixtures, storageFactory{
			name: "sftp",
			new: func(t *testing.T) (storage.Storage, func()) {
				t.Helper()
				ctx := context.Background()
				container, host, port := startSFTPContainer(t, ctx)
				t.Cleanup(func() { shutdownContainer(t, container) })
				cfg := sftpstorage.Config{
					Host:           host,
					Port:           port,
					User:           "storage",
					Password:       "storage",
					KnownHostsPath: containerKnownHosts(t, ctx, container, host, port),
					Prefix:         "upload/itest",
				}
				var (
					store storage.Storage
					err   error
				)
				deadline := time.Now().Add(10 * time.Second)
				for {
					store, err = storage.Build(ctx, cfg)
					if err == nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatalf("build sftp storage: %v", err)
					}
					time.Sleep(250 * time.Millisecond)
				}
				return store, func() {
					_ = store.Close()
				}
			},
		})
	}
	return fixtures
}

// verifyWalk ensures supported walkers expose nested objects using logical relative paths.
func verifyWalk(t *testing.T, store storage.Storage) {
	t.Helper()

	var walked []string
	err := store.Walk(context.Background(), "", func(entry storage.Entry) error {
		walked = append(walked, entry.Path)
		return nil
	})
	if err != nil {
		if errors.Is(err, storage.ErrUnsupported) {
			t.Skip("Walk not supported; skipping")
		}
		t.Fatalf("Walk: %v", err)
	}
	if len(walked) == 0 {
		t.Fatalf("Walk returned no entries")
	}
	if !containsPath(walked, "folder1/fileA.txt") {
		t.Fatalf("Walk missing expected object, got %v", walked)
	}
}

// containsPath tolerates backend fixture prefixes while preserving the expected path-component boundary.
func containsPath(paths []string, want string) bool {
	for _, path := range paths {
		if path == want || strings.HasSuffix(path, "/"+want) {
			return true
		}
	}
	return false
}

// waitForRustFSBucket retries temporary readiness failures after the HTTP health endpoint comes up.
func waitForRustFSBucket(ctx context.Context, ensure func(context.Context) error) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		err := ensure(ctx)
		var response interface{ HTTPStatusCode() int }
		if !errors.As(err, &response) || response.HTTPStatusCode() != http.StatusServiceUnavailable {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-ticker.C:
		}
	}
}

// startRustFSContainer provides an isolated S3-compatible endpoint for the shared contract suite.
func startRustFSContainer(t *testing.T, ctx context.Context) (testcontainers.Container, string) {
	t.Helper()

	req := testcontainers.ContainerRequest{
		Image: "rustfs/rustfs:1.0.6@sha256:ee717072290bec9b11abfc0365f8310b00df1cd9b3639943edae47bdef05044a",
		Env: map[string]string{
			"RUSTFS_ACCESS_KEY":     "storage-test",
			"RUSTFS_SECRET_KEY":     "storage-test-password",
			"RUSTFS_CONSOLE_ENABLE": "false",
		},
		ExposedPorts: []string{"9000/tcp"},
		Cmd:          []string{"/data"},
		WaitingFor:   wait.ForHTTP("/health").WithPort("9000/tcp").WithStartupTimeout(30 * time.Second),
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		t.Fatalf("start RustFS container: %v", err)
	}

	host, err := container.Host(ctx)
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("RustFS host: %v", err)
	}
	port, err := container.MappedPort(ctx, "9000/tcp")
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("RustFS mapped port: %v", err)
	}
	return container, "http://" + host + ":" + port.Port()
}

// startSFTPContainer provides an isolated SSH transport with the credentials expected by the fixture.
func startSFTPContainer(t *testing.T, ctx context.Context) (testcontainers.Container, string, int) {
	t.Helper()

	req := testcontainers.ContainerRequest{
		Image:        "atmoz/sftp@sha256:0960390462a4441dbb63698d7c185b76a41ffcee7b78ff4adf275f3e66f9c475",
		ExposedPorts: []string{"22/tcp"},
		Cmd:          []string{"storage:storage:::upload"},
		WaitingFor:   wait.ForListeningPort("22/tcp").WithStartupTimeout(30 * time.Second),
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		t.Fatalf("start sftp container: %v", err)
	}

	host, err := container.Host(ctx)
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("sftp host: %v", err)
	}
	port, err := container.MappedPort(ctx, "22/tcp")
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("sftp mapped port: %v", err)
	}
	parsed, err := strconv.Atoi(port.Port())
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("parse sftp mapped port: %v", err)
	}
	return container, host, parsed
}

// containerKnownHosts trusts the fixture's host key through the Docker control
// channel, independently of the SFTP connection being tested.
func containerKnownHosts(t *testing.T, ctx context.Context, container testcontainers.Container, host string, port int) string {
	t.Helper()
	var lines []string
	address := net.JoinHostPort(host, strconv.Itoa(port))
	for _, kind := range []string{"ed25519", "rsa"} {
		f, err := container.CopyFileFromContainer(ctx, "/etc/ssh/ssh_host_"+kind+"_key.pub")
		if err != nil {
			t.Fatalf("read fixture host key: %v", err)
		}
		data, err := io.ReadAll(f)
		if err := errors.Join(err, f.Close()); err != nil {
			t.Fatalf("read fixture host key: %v", err)
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey(data)
		if err != nil {
			t.Fatalf("parse fixture host key: %v", err)
		}
		lines = append(lines, knownhosts.Line([]string{address}, key))
	}
	name := filepath.Join(t.TempDir(), "known_hosts")
	if err := os.WriteFile(name, []byte(strings.Join(lines, "\n")+"\n"), 0600); err != nil {
		t.Fatalf("write fixture known_hosts: %v", err)
	}
	return name
}

// startRedisContainer provides a real Redis server for commands that miniredis cannot model faithfully.
func startRedisContainer(t *testing.T, ctx context.Context) (testcontainers.Container, string) {
	t.Helper()

	req := testcontainers.ContainerRequest{
		Image:        "redis:7.4-alpine@sha256:7f7d30b7fdd09467bac58198a1f166dd69789d348d4fe859cccb20e0cf287fbe",
		ExposedPorts: []string{"6379/tcp"},
		WaitingFor:   wait.ForListeningPort("6379/tcp").WithStartupTimeout(30 * time.Second),
	}
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req,
		Started:          true,
	})
	if err != nil {
		t.Fatalf("start redis container: %v", err)
	}

	host, err := container.Host(ctx)
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("redis host: %v", err)
	}
	port, err := container.MappedPort(ctx, "6379/tcp")
	if err != nil {
		shutdownContainer(t, container)
		t.Fatalf("redis mapped port: %v", err)
	}
	return container, host + ":" + port.Port()
}

// shutdownContainer uses a detached timeout so canceled test contexts cannot leak containers.
func shutdownContainer(t *testing.T, container testcontainers.Container) {
	t.Helper()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = container.Terminate(shutdownCtx)
}

// memFactory publishes readiness after the server has initialized its shutdown state.
type memFactory struct {
	root  string
	ready chan struct{}
	once  sync.Once
}

// NewDriver isolates the embedded FTP server inside the test's temporary filesystem.
func (f *memFactory) NewDriver() (server.Driver, error) {
	f.once.Do(func() { close(f.ready) })
	return &memDriver{root: f.root, perm: server.NewSimplePerm("user", "group")}, nil
}

type memDriver struct {
	root string
	perm server.Perm
}

// Init remains empty because the fixture driver receives all state from its factory.
func (d *memDriver) Init(*server.Conn) {}

// Stat exposes operating-system metadata through the FTP server's file-info contract.
func (d *memDriver) Stat(p string) (server.FileInfo, error) {
	fi, err := os.Stat(d.abs(p))
	if err != nil {
		return nil, err
	}
	return fileInfo{FileInfo: fi}, nil
}

// ChangeDir rejects files so the embedded server preserves FTP directory semantics.
func (d *memDriver) ChangeDir(p string) error {
	fi, err := os.Stat(d.abs(p))
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return os.ErrInvalid
	}
	return nil
}

// ListDir forwards immediate children because recursive traversal belongs to the client under test.
func (d *memDriver) ListDir(p string, cb func(server.FileInfo) error) error {
	entries, err := os.ReadDir(d.abs(p))
	if err != nil {
		return err
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if err := cb(fileInfo{FileInfo: info}); err != nil {
			return err
		}
	}
	return nil
}

// DeleteDir removes fixture subtrees so backend cleanup cannot leave temporary state behind.
func (d *memDriver) DeleteDir(p string) error { return os.RemoveAll(d.abs(p)) }

// DeleteFile removes only the requested fixture object.
func (d *memDriver) DeleteFile(p string) error { return os.Remove(d.abs(p)) }

// Rename delegates to the filesystem so the FTP adapter exercises a server-side rename.
func (d *memDriver) Rename(from, to string) error {
	return os.Rename(d.abs(from), d.abs(to))
}

// MakeDir creates missing ancestors because object paths may arrive before explicit directory markers.
func (d *memDriver) MakeDir(p string) error {
	return os.MkdirAll(d.abs(p), 0o755)
}

// GetFile serves complete objects because the storage contract does not request resumed downloads.
func (d *memDriver) GetFile(p string, _ int64) (int64, io.ReadCloser, error) {
	f, err := os.Open(d.abs(p))
	if err != nil {
		return 0, nil, err
	}
	info, _ := f.Stat()
	return info.Size(), f, nil
}

// PutFile truncates existing objects to match storage Put replacement semantics.
func (d *memDriver) PutFile(p string, r io.Reader, _ bool) (int64, error) {
	fp := d.abs(p)
	if err := os.MkdirAll(filepath.Dir(fp), 0o755); err != nil {
		return 0, err
	}
	f, err := os.Create(fp)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return io.Copy(f, r)
}

// abs maps FTP-root-relative paths into the test's isolated filesystem.
func (d *memDriver) abs(p string) string {
	if p == "" || p == "." || p == "/" {
		return d.root
	}
	return filepath.Join(d.root, p)
}

type fileInfo struct {
	os.FileInfo
}

// Owner supplies stable metadata required by the embedded FTP server.
func (f fileInfo) Owner() string { return "user" }

// Group supplies stable metadata required by the embedded FTP server.
func (f fileInfo) Group() string { return "group" }

// pickPort asks the kernel for an ephemeral port to reduce collisions between concurrent suites.
func pickPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick port: %v", err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startEmbeddedFTPServer exposes the temporary fixture tree through a real FTP protocol boundary.
func startEmbeddedFTPServer(t *testing.T, host string, port int, root string) *server.Server {
	t.Helper()
	ready := make(chan struct{})
	srv := server.NewServer(&server.ServerOpts{
		Factory:  &memFactory{root: root, ready: ready},
		Port:     port,
		Hostname: host,
		Auth:     &server.SimpleAuth{Name: "ftpuser", Password: "ftppass"},
		// Keep passive listeners outside the macOS ephemeral client port range.
		PassivePorts: "20000-40000",
	})
	stopped := make(chan error, 1)
	go func() { stopped <- srv.ListenAndServe() }()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ready:
			return srv
		case err := <-stopped:
			t.Fatalf("start embedded FTP server: %v", err)
		case <-timeout.C:
			t.Fatal("embedded FTP server did not initialize within 5 seconds")
		case <-tick.C:
			conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(port)), 100*time.Millisecond)
			if err == nil {
				_ = conn.Close()
			}
		}
	}
}
