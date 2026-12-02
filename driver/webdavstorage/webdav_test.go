package webdavstorage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/goforj/storage/storagecore"
)

const responseStart = `<multistatus xmlns="DAV:">`
const responseEnd = "</multistatus>"
const collection = `<propstat><prop><resourcetype><collection/></resourcetype></prop><status>HTTP/1.1 200 OK</status></propstat>`
const regularFile = `<propstat><prop><resourcetype/><getcontentlength>3</getcontentlength></prop><status>HTTP/1.1 200 OK</status></propstat>`

// davRow constructs a multistatus resource response.
func davRow(href, properties string) string {
	return "<response><href>" + href + "</href>" + properties + "</response>"
}

// TestPropfindValidation guards collection paths and checks multistatus failures.
func TestPropfindValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		status int
		list   bool
		want   error
	}{
		{"forbidden response", "", 403, true, storagecore.ErrForbidden},
		{"missing resource", "", 404, false, storagecore.ErrNotFound},
		{"unsupported response", "", 200, false, storagecore.ErrUnsupported},
		{"bad XML", "<not-xml", 207, false, nil},
		{"empty href", davRow("", collection), 207, false, storagecore.ErrUnsupported},
		{"invalid href", davRow("%xy", collection), 207, true, storagecore.ErrUnsupported},
		{"foreign origin", davRow("https://foreign.example/files/dir/", collection), 207, true, storagecore.ErrUnsupported},
		{"unrelated href", davRow("/neighbour/dir", collection), 207, false, storagecore.ErrUnsupported},
		{"missing properties", davRow("/files/dir/", ""), 207, false, storagecore.ErrUnsupported},
		{"no root row", davRow("/files/dir/child", regularFile), 207, true, storagecore.ErrNotFound},
		{"no matching stat row", davRow("/files/dir/child", regularFile), 207, false, storagecore.ErrNotFound},
		{"failed row", davRow("/files/dir/child", "<status>HTTP/1.1 403 Forbidden</status>"), 207, true, nil},
		{"listing a file", davRow("/files/dir", regularFile), 207, true, storagecore.ErrForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "PROPFIND" || !strings.HasPrefix(r.URL.Path, "/files/") {
					t.Errorf("PROPFIND request = %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, responseStart+tc.body+responseEnd)
			}))
			t.Cleanup(server.Close)
			disk, err := New(Config{Endpoint: server.URL + "/files/"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.list {
				_, err = disk.List("dir")
			} else {
				_, err = disk.Stat("dir")
			}
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestMutationSafety verifies mkdir races and rejects partial or recursive mutations.
func TestMutationSafety(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case "PROPFIND":
			w.WriteHeader(http.StatusMultiStatus)
			resource := regularFile
			if strings.HasSuffix(r.URL.Path, "/folder") {
				resource = collection
			}
			_, _ = io.WriteString(w, responseStart+davRow(r.URL.EscapedPath(), resource)+responseEnd)
		case "MKCOL":
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "MOVE":
			if r.Header.Get("Overwrite") != "F" || !strings.HasSuffix(r.Header.Get("Destination"), "/target") {
				t.Errorf("unsafe move headers = %v", r.Header)
			}
			w.WriteHeader(http.StatusMultiStatus)
		case "COPY":
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			t.Errorf("unexpected mutation %s", r.Method)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	httpClient, err := storagecore.NewRemoteHTTP(server.URL, func(*http.Request) error { return nil }, false)
	if err != nil {
		t.Fatal(err)
	}
	d := &backend{http: httpClient}
	ctx := context.Background()
	if err := d.MakeDir(ctx, "folder"); err != nil {
		t.Fatalf("already-created collection error = %v", err)
	}
	if err := d.MakeDir(ctx, "file"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("MKCOL on file error = %v", err)
	}
	if err := d.Delete(ctx, "folder"); !errors.Is(err, storagecore.ErrUnsupported) {
		t.Fatalf("recursive delete error = %v", err)
	}
	if err := d.Move(ctx, "file", "target"); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("partial MOVE error = %v", err)
	}
	if err := d.Copy(ctx, "file", "target"); !errors.Is(err, storagecore.ErrConflict) {
		t.Fatalf("occupied COPY destination error = %v", err)
	}
}

// TestWebDAVSetup rejects unsafe endpoints and credentials without a username.
func TestWebDAVSetup(t *testing.T) {
	for _, cfg := range []Config{
		{Endpoint: "https://files.example", Password: "fixture"},
		{Endpoint: "http://files.example"},
	} {
		if _, err := New(cfg); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid setup error = %v", err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := open(ctx, Config{Endpoint: "https://files.example"}.ResolvedConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled setup = %v", err)
	}
}
