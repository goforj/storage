//go:build integration

package all

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/azureblobstorage"
	"github.com/goforj/storage/driver/smbstorage"
	"github.com/goforj/storage/storagecore"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

const (
	testShare = "storage"
	testUser  = "storage"
	testPass  = "storage-integration-password"
)

// newAzureFixture provisions a container before exercising the public disk constructors.
func newAzureFixture(t *testing.T) (storage.Storage, func()) {
	t.Helper()
	cfg := azureFixtureConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	disk, err := storage.Build(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return disk, func() {}
}

// azureFixtureConfig creates an empty container for one test.
func azureFixtureConfig(t *testing.T) azureblobstorage.Config {
	t.Helper()
	const account = "storagetest"
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x55}, 64))
	endpoint := startFixture(t, "10000/tcp", testcontainers.ContainerRequest{
		Image: "mcr.microsoft.com/azure-storage/azurite:3.35.0@sha256:647c63a91102a9d8e8000aab803436e1fc85fbb285e7ce830a82ee5d6661cf37",
		Env:   map[string]string{"AZURITE_ACCOUNTS": account + ":" + key},
		Cmd:   []string{"azurite-blob", "--blobHost", "0.0.0.0", "--skipApiVersionCheck", "--disableTelemetry"},
	})
	// The Azure SDK recognizes IP literals as emulator-style SAS endpoints.
	if _, port, err := net.SplitHostPort(endpoint); err == nil && strings.HasPrefix(endpoint, "localhost:") {
		endpoint = net.JoinHostPort("127.0.0.1", port)
	}
	connection := fmt.Sprintf("DefaultEndpointsProtocol=http;AccountName=%s;AccountKey=%s;BlobEndpoint=http://%s/%s",
		account, key, endpoint, account)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := azblob.NewClientFromConnectionString(connection, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CreateContainer(ctx, "integration", nil); err != nil {
		t.Fatalf("create Azurite container: %v", err)
	}
	return azureblobstorage.Config{Container: "integration", ConnectionString: connection, Prefix: "scope"}
}

// newSMBFixture connects directly over SMB and closes the disk before stopping Samba.
func newSMBFixture(t *testing.T) (storage.Storage, func()) {
	t.Helper()
	cfg := smbFixtureConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	disk, err := storage.Build(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return disk, func() {
		if err := disk.Close(); err != nil {
			t.Errorf("close SMB disk: %v", err)
		}
	}
}

// smbFixtureConfig provisions a share with a disposable user account.
func smbFixtureConfig(t *testing.T) smbstorage.Config {
	t.Helper()
	endpoint := startFixture(t, "445/tcp", testcontainers.ContainerRequest{
		Image: "ghcr.io/dockur/samba:4.23.10@sha256:2a0452a12b7a244a22f18d0f233101bb8d4952b5500ae263905e3b9dad3bf2ae",
		Env:   map[string]string{"NAME": testShare, "USER": testUser, "PASS": testPass},
	})
	return smbstorage.Config{Address: endpoint, Share: testShare, User: testUser, Password: testPass, Prefix: "scope"}
}

// startFixture uses an ephemeral port and always schedules container cleanup.
func startFixture(t *testing.T, port string, req testcontainers.ContainerRequest) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	req.ExposedPorts = []string{port}
	req.WaitingFor = wait.ForListeningPort(port).WithStartupTimeout(45 * time.Second)
	container, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: req, Started: true,
	})
	if container != nil {
		t.Cleanup(func() { shutdownContainer(t, container) })
	}
	if err != nil {
		t.Fatalf("start %s: %v", req.Image, err)
	}
	host, err := container.Host(ctx)
	if err != nil {
		t.Fatal(err)
	}
	mapped, err := container.MappedPort(ctx, port)
	if err != nil {
		t.Fatal(err)
	}
	return net.JoinHostPort(host, mapped.Port())
}

// TestAzureBlobStreaming checks metadata, exact bytes, ETags, and SAS against Azurite.
func TestAzureBlobStreaming(t *testing.T) {
	if !integrationDriverEnabled("azureblob") {
		t.Skip("Azure Blob integration disabled")
	}
	disk, cleanup := newAzureFixture(t)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	objects, err := storage.Objects(disk)
	if err != nil {
		t.Fatal(err)
	}
	const opaque = "raw/./folder//file.txt"
	payload := bytes.Repeat([]byte("abc123"), 900_000)
	info, err := objects.PutObject(ctx, opaque, bytes.NewReader(payload), storagecore.PutObjectOptions{
		Size: int64(len(payload)), Metadata: storagecore.ObjectMetadata{ContentType: "text/plain", Values: map[string]string{"source": "integration"}},
	})
	if err != nil || info.ETag == "" {
		t.Fatalf("PutObject: %+v, %v", info, err)
	}
	if _, err := objects.PutObject(ctx, opaque, strings.NewReader("short"), storagecore.PutObjectOptions{Size: 6}); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("short stream error = %v", err)
	}
	if _, err := objects.PutObject(ctx, opaque, strings.NewReader("extra"), storagecore.PutObjectOptions{Size: 4}); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("long stream error = %v", err)
	}
	reader, err := objects.OpenObject(ctx, opaque, storagecore.OpenObjectOptions{IfMatch: info.ETag})
	if err != nil {
		t.Fatal(err)
	}
	data, readErr := io.ReadAll(reader)
	if err := errors.Join(readErr, reader.Close()); err != nil || !bytes.Equal(data, payload) ||
		reader.Info.Metadata.ContentType != "text/plain" || reader.Info.Metadata.Values["source"] != "integration" {
		t.Fatalf("stream size=%d info=%+v error=%v", len(data), reader.Info, err)
	}
	if _, err := objects.OpenObject(ctx, opaque, storagecore.OpenObjectOptions{IfMatch: `"wrong"`}); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("ETag mismatch error = %v", err)
	}
	var keys []string
	if err := objects.WalkObjects(ctx, "raw/", func(info storagecore.ObjectInfo) error {
		keys = append(keys, info.Key)
		return nil
	}); err != nil || len(keys) != 1 || keys[0] != opaque {
		t.Fatalf("WalkObjects = %v, %v", keys, err)
	}
	stop := errors.New("stop object walk")
	if err := objects.WalkObjects(ctx, "raw/", func(storagecore.ObjectInfo) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("WalkObjects callback error = %v", err)
	}
	if err := disk.Put(ctx, "signed.txt", []byte("signed")); err != nil {
		t.Fatal(err)
	}
	signed, err := disk.URL(ctx, "signed.txt")
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, signed, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(response.Body)
	if err := errors.Join(readErr, response.Body.Close()); err != nil || response.StatusCode != http.StatusOK || string(body) != "signed" {
		t.Fatalf("SAS read status=%d body=%q error=%v", response.StatusCode, body, err)
	}
}

// TestAzureBlobDirectorySafety protects opaque objects while removing actual directory markers.
func TestAzureBlobDirectorySafety(t *testing.T) {
	if !integrationDriverEnabled("azureblob") {
		t.Skip("Azure Blob integration disabled")
	}
	disk, cleanup := newAzureFixture(t)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := disk.MakeDir(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Delete(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	objects, err := storage.Objects(disk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := objects.PutObject(ctx, "opaque/", strings.NewReader("data"), storagecore.PutObjectOptions{Size: 4}); err != nil {
		t.Fatal(err)
	}
	if err := disk.Delete(ctx, "opaque"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("Delete attempted to remove an opaque object, error = %v", err)
	}
	reader, err := objects.OpenObject(ctx, "opaque/", storagecore.OpenObjectOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	var compressed bytes.Buffer
	encoder := gzip.NewWriter(&compressed)
	if _, err := encoder.Write([]byte("preserve the stored bytes")); err != nil {
		t.Fatal(err)
	}
	if err := encoder.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := objects.PutObject(ctx, "compressed", bytes.NewReader(compressed.Bytes()), storagecore.PutObjectOptions{
		Size: int64(compressed.Len()), Metadata: storagecore.ObjectMetadata{ContentEncoding: "gzip"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := disk.Copy(ctx, "compressed", "copy"); err != nil {
		t.Fatal(err)
	}
	if got, err := disk.Get(ctx, "copy"); err != nil || !bytes.Equal(got, compressed.Bytes()) {
		t.Fatalf("copy did not preserve encoded bytes, length %d, error %v", len(got), err)
	}
}

// TestSMBStagedOverwrite checks replacement, rejected destinations, and temporary cleanup.
func TestSMBStagedOverwrite(t *testing.T) {
	if !integrationDriverEnabled("smb") {
		t.Skip("SMB integration disabled")
	}
	disk, cleanup := newSMBFixture(t)
	t.Cleanup(cleanup)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, data := range []string{"original", "replacement"} {
		if err := disk.Put(ctx, "files/item", []byte(data)); err != nil {
			t.Fatal(err)
		}
		if got, err := disk.Get(ctx, "files/item"); err != nil || string(got) != data {
			t.Fatalf("read after replacement = %q, %v", got, err)
		}
	}
	if err := disk.MakeDir(ctx, "files/directory"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Copy(ctx, "files/item", "files/directory"); err == nil {
		t.Fatal("copy replaced a directory")
	}
	if entries, err := disk.List(ctx, "files"); err != nil || len(entries) != 2 ||
		entries[0].Path != "files/directory" || !entries[0].IsDir || entries[1].Path != "files/item" {
		t.Fatalf("unexpected entries after rejected staged replacement = %v, %v", entries, err)
	}
}

// TestDirectDriverConstructors tests the native constructors and synchronous APIs without the root adapter.
func TestDirectDriverConstructors(t *testing.T) {
	t.Run("azureblob", func(t *testing.T) {
		if !integrationDriverEnabled("azureblob") {
			t.Skip("Azure Blob integration disabled")
		}
		disk, err := azureblobstorage.New(context.Background(), azureFixtureConfig(t))
		if err != nil {
			t.Fatal(err)
		}
		checkDirectOperations(t, disk)
		if url, err := disk.URL(context.Background(), "file"); err != nil || url == "" {
			t.Fatalf("Azure Blob URL = %q, %v", url, err)
		}
	})
	t.Run("smb", func(t *testing.T) {
		if !integrationDriverEnabled("smb") {
			t.Skip("SMB integration disabled")
		}
		cfg := smbFixtureConfig(t)
		cfg.Prefix = ""
		bad := cfg
		bad.Share = "unknown-share"
		if disk, err := smbstorage.New(context.Background(), bad); err == nil {
			disk.Close()
			t.Fatal("mounted a missing share")
		}
		disk, err := smbstorage.New(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := errors.Join(disk.Close(), disk.Close()); err != nil {
				t.Errorf("close SMB disk: %v", err)
			}
		})
		checkDirectOperations(t, disk)
		if err := disk.Put(context.Background(), "prefix-is-file", nil); err != nil {
			t.Fatal(err)
		}
		if err := disk.Put(context.Background(), "prefix-is-file/nested/file", nil); !errors.Is(err, storage.ErrForbidden) {
			t.Fatalf("Put through a file error = %v", err)
		}
		if err := disk.Copy(context.Background(), "folder", "copy"); !errors.Is(err, storage.ErrForbidden) {
			t.Fatalf("Copy directory error = %v", err)
		}
		if err := disk.Move(context.Background(), "folder", "prefix-is-file/child"); !errors.Is(err, storage.ErrForbidden) {
			t.Fatalf("Move into file path error = %v", err)
		}
		bad = cfg
		bad.Prefix += "/prefix-is-file"
		if unexpected, err := smbstorage.New(context.Background(), bad); !errors.Is(err, storage.ErrForbidden) {
			if unexpected != nil {
				unexpected.Close()
			}
			t.Fatalf("SMB config accepted a file as a prefix: %v", err)
		}
		if _, err := disk.URL(context.Background(), "file"); !errors.Is(err, storage.ErrUnsupported) {
			t.Fatalf("SMB URL error = %v", err)
		}
	})
}

// checkDirectOperations verifies the standalone driver contract and rejected mutations.
func checkDirectOperations(t *testing.T, disk storagecore.Storage) {
	t.Helper()
	ctx := t.Context()
	if err := disk.MakeDir(ctx, "folder"); err != nil {
		t.Fatal(err)
	}
	if err := disk.MakeDir(ctx, "folder"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(ctx, "folder/file", []byte("original")); err != nil {
		t.Fatal(err)
	}
	if err := disk.MakeDir(ctx, "folder/file"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("MakeDir on file error = %v", err)
	}
	if err := disk.Delete(ctx, "folder"); err == nil {
		t.Fatal("Delete removed a non-empty directory")
	}
	if err := disk.Copy(ctx, "folder/file", "folder/file"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Move(ctx, "folder/file", "folder/file"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Move(ctx, "missing", "unused"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Move missing source error = %v", err)
	}
	if err := disk.Move(ctx, "folder/file", "../outside"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("Move outside disk error = %v", err)
	}
	if err := disk.Copy(ctx, "folder", "folder"); err == nil {
		t.Fatal("Copy accepted a directory")
	}
	if err := disk.Move(ctx, "folder", "folder/child"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("moving directory into itself error = %v", err)
	}
	if _, err := disk.List(ctx, "folder/file"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("List on file error = %v", err)
	}
	if _, err := disk.List(ctx, "missing"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("List missing directory error = %v", err)
	}
	if entries, err := disk.List(ctx, ""); err != nil || len(entries) != 1 || entries[0].Path != "folder" {
		t.Fatalf("List root = %v, %v", entries, err)
	}
	pager := disk.(storagecore.PagedStorage)
	if page, err := pager.ListPage(ctx, "folder", 0, 1); err != nil || len(page.Entries) != 1 {
		t.Fatalf("ListPage = %+v, %v", page, err)
	}
	if _, err := pager.ListPage(ctx, "folder/file", 0, 1); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("ListPage on file error = %v", err)
	}
	if entry, err := disk.Stat(ctx, "folder/file"); err != nil || entry.IsDir || entry.Size != 8 {
		t.Fatalf("Stat file = %+v, %v", entry, err)
	}
	stop := errors.New("stop walk")
	for _, path := range []string{"folder", "folder/file"} {
		if err := disk.Walk(ctx, path, func(storagecore.Entry) error { return stop }); !errors.Is(err, stop) {
			t.Fatalf("Walk(%q) callback error = %v", path, err)
		}
	}
	// Cancel after the first entry while more entries remain in the directory.
	if err := disk.Put(ctx, "folder/other", nil); err != nil {
		t.Fatal(err)
	}
	walkCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	calls := 0
	err := disk.Walk(walkCtx, "folder", func(storagecore.Entry) error {
		calls++
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || calls != 1 {
		t.Fatalf("canceled walk made %d callbacks and returned %v", calls, err)
	}
	if got, err := disk.Get(ctx, "folder/file"); err != nil || string(got) != "original" {
		t.Fatalf("Get file = %q, %v", got, err)
	}
	if err := disk.Copy(ctx, "missing", "unused"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Copy missing source error = %v", err)
	}
	if err := disk.Delete(ctx, "folder/file"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Delete(ctx, "folder/file"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("Delete missing file error = %v", err)
	}
	if present, err := disk.Exists(ctx, "folder/file"); err != nil || present {
		t.Fatalf("Exists after delete = %t, %v", present, err)
	}
}

// TestAzureBlobMoveRejectsAmbiguousSources verifies preflight leaves both sides untouched.
func TestAzureBlobMoveRejectsAmbiguousSources(t *testing.T) {
	if !integrationDriverEnabled("azureblob") {
		t.Skip("Azure Blob integration disabled")
	}
	disk, cleanup := newAzureFixture(t)
	t.Cleanup(cleanup)
	objects, err := storage.Objects(disk)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		keys []string
	}{
		{name: "file and prefix", keys: []string{"pair", "pair/child"}},
		{name: "opaque root marker", keys: []string{""}},
		{name: "opaque nested marker", keys: []string{"nested/"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := t.Context()
			source := test.name + "/source"
			destination := test.name + "/archive"
			keys := []string{source + "/ordinary"}
			for _, key := range test.keys {
				keys = append(keys, source+"/"+key)
			}
			const contents = "keep me"
			for _, key := range keys {
				if _, err := objects.PutObject(ctx, key, strings.NewReader(contents), storagecore.PutObjectOptions{Size: int64(len(contents))}); err != nil {
					t.Fatal(err)
				}
			}
			if err := disk.Move(ctx, source, destination); !errors.Is(err, storage.ErrConflict) {
				t.Fatalf("Move = %v, want ErrConflict", err)
			}
			if _, err := disk.Stat(ctx, destination); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("move touched the destination: %v", err)
			}
			for _, key := range keys {
				file, err := objects.OpenObject(ctx, key, storagecore.OpenObjectOptions{})
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(file)
				closeErr := file.Close()
				if err != nil || closeErr != nil || string(data) != contents {
					t.Fatalf("%s = %q, read %v, close %v", key, data, err, closeErr)
				}
			}
		})
	}
}
