package gcsstorage

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/goforj/storage/storagecore"
)

// TestGCSStorageWithFakeServer verifies CRUD, listing, walking, and emulator URL behavior over HTTP.
func TestGCSStorageWithFakeServer(t *testing.T) {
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
	defer server.Stop()

	server.CreateBucketWithOpts(fakestorage.CreateBucketOpts{Name: "gcs-test"})

	disk, err := New(context.Background(), Config{
		Bucket:   "gcs-test",
		Endpoint: server.URL(),
		Prefix:   "itest",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := disk.Put(context.Background(), "docs/readme.txt", []byte("hello")); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, err := disk.Get(context.Background(), "docs/readme.txt")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != "hello" {
		t.Fatalf("Get got %q", got)
	}

	server.CreateObject(fakestorage.Object{
		ObjectAttrs: fakestorage.ObjectAttrs{
			BucketName: "gcs-test", Name: "itest/copies/source",
			ContentType: "text/plain", Metadata: map[string]string{"purpose": "copy-test"},
		},
		Content: []byte("provider copy"),
	})
	if err := disk.Put(context.Background(), "copies/destination", []byte("old data")); err != nil {
		t.Fatal(err)
	}
	if err := disk.Copy(context.Background(), "copies/source", "copies/destination"); err != nil {
		t.Fatal(err)
	}
	copied, err := server.GetObject("gcs-test", "itest/copies/destination")
	if err != nil || string(copied.Content) != "provider copy" || copied.ContentType != "text/plain" || copied.Metadata["purpose"] != "copy-test" {
		t.Fatalf("copied object = %+v, %v", copied, err)
	}
	if err := disk.Move(context.Background(), "copies/source", "copies/moved"); err != nil {
		t.Fatal(err)
	}
	if exists, err := disk.Exists(context.Background(), "copies/source"); err != nil || exists {
		t.Fatalf("move source exists = %v, %v", exists, err)
	}

	exists, err := disk.Exists(context.Background(), "docs/readme.txt")
	if err != nil || !exists {
		t.Fatalf("Exists err=%v exists=%v", err, exists)
	}

	if err := disk.Put(context.Background(), "docs/nested/file.txt", []byte("nested")); err != nil {
		t.Fatalf("Put nested: %v", err)
	}

	entries, err := disk.List(context.Background(), "docs")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) < 2 {
		t.Fatalf("List entries = %+v", entries)
	}

	var walked []string
	if err := disk.Walk(context.Background(), "docs", func(entry storagecore.Entry) error {
		walked = append(walked, entry.Path)
		return nil
	}); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(walked) < 2 {
		t.Fatalf("Walk entries = %v", walked)
	}

	url, err := disk.URL(context.Background(), "docs/readme.txt")
	if !errors.Is(err, storagecore.ErrUnsupported) || url != "" {
		t.Fatalf("URL err=%v url=%q", err, url)
	}

	if err := disk.Delete(context.Background(), "docs/readme.txt"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	exists, err = disk.Exists(context.Background(), "docs/readme.txt")
	if err != nil || exists {
		t.Fatalf("Exists after delete err=%v exists=%v", err, exists)
	}
}

// pickPort asks the kernel for an available loopback port for the fake GCS server.
func pickPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick port: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
