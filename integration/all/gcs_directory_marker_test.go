//go:build integration

package all

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strconv"
	"testing"

	"github.com/fsouza/fake-gcs-server/fakestorage"
	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/gcsstorage"
)

// TestGCSDirectoryOperationsPreserveRawObjects checks the GCS JSON API calls against an emulator.
func TestGCSDirectoryOperationsPreserveRawObjects(t *testing.T) {
	if !integrationDriverEnabled("gcs") {
		t.Skip("GCS fixture is disabled")
	}
	const bucket = "storage-directory-marker"
	const host = "127.0.0.1"
	port := pickPort(t)
	server, err := fakestorage.NewServerWithOptions(fakestorage.Options{
		Scheme:     "http",
		Host:       host,
		Port:       uint16(port),
		PublicHost: net.JoinHostPort(host, strconv.Itoa(port)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(server.Stop)
	server.CreateBucketWithOpts(fakestorage.CreateBucketOpts{Name: bucket})

	for _, test := range []struct {
		name  string
		key   string
		child bool
		run   func(context.Context, storage.Storage) error
	}{
		{name: "mkdir", key: "report/", run: func(ctx context.Context, disk storage.Storage) error {
			return disk.MakeDir(ctx, "report")
		}},
		{name: "delete", key: "report/", run: func(ctx context.Context, disk storage.Storage) error {
			return disk.Delete(ctx, "report")
		}},
		{name: "move root marker", key: "report/", run: func(ctx context.Context, disk storage.Storage) error {
			return disk.Move(ctx, "report", "archived")
		}},
		{name: "move nested marker", key: "report/nested/", child: true, run: func(ctx context.Context, disk storage.Storage) error {
			return disk.Move(ctx, "report", "archived")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := t.Name()
			fixture := func(key string, contents []byte) fakestorage.Object {
				return fakestorage.Object{
					ObjectAttrs: fakestorage.ObjectAttrs{BucketName: bucket, Name: prefix + "/" + key},
					Content:     contents,
				}
			}
			initial := []fakestorage.Object{fixture(test.key, []byte("original opaque object contents"))}
			if test.child {
				initial = append(initial, fixture("report/contents.txt", []byte("keep me")))
			}
			for _, object := range initial {
				server.CreateObject(object)
			}

			ctx := t.Context()
			disk, err := storage.Build(ctx, gcsstorage.Config{Bucket: bucket, Prefix: prefix, Endpoint: server.URL()})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = disk.Close() })

			if err := test.run(ctx, disk); !errors.Is(err, storage.ErrConflict) {
				t.Fatalf("operation returned %v, want ErrConflict", err)
			}
			for _, want := range initial {
				got, err := server.GetObject(bucket, want.Name)
				if err != nil || !bytes.Equal(got.Content, want.Content) {
					t.Fatalf("object %q changed to %q, lookup error = %v", want.Name, got.Content, err)
				}
			}
			if _, err := disk.Stat(ctx, "archived"); !errors.Is(err, storage.ErrNotFound) {
				t.Fatalf("unexpected destination after failed move, Stat error = %v", err)
			}
		})
	}
}
