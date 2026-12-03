package onedrivestorage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/goforj/storage/storagecore"
)

// testToken supplies a disposable Graph fixture credential.
func testToken(context.Context) (string, error) { return "fixture", nil }

// newTestBackend constructs a direct Graph backend with an in-process fixture.
func newTestBackend(t *testing.T, handler http.HandlerFunc) *backend {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	token := storagecore.RemoteTokenSource(testToken)
	client, err := storagecore.NewRemoteHTTP(server.URL, storagecore.RemoteBearer(&token), true)
	if err != nil {
		t.Fatal(err)
	}
	return &backend{http: client, drive: "drives/library"}
}

// TestLibraryPagination checks the scoped folder, next links, and remote item filtering.
func TestLibraryPagination(t *testing.T) {
	for _, loop := range []bool{false, true} {
		d := newTestBackend(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer fixture" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch r.URL.Path {
			case "/drives/library/items/scoped":
				_, _ = io.WriteString(w, `{"id":"scoped","name":"scope","folder":{}}`)
			case "/drives/library/items/scoped/children":
				next := "http://" + r.Host + "/drives/library/items/scoped/children"
				if r.URL.Query().Get("page") == "" {
					_, _ = io.WriteString(w, `{"value":[{"id":"1","name":"first","file":{}},{"id":"link","name":"link","remoteItem":{}}],"@odata.nextLink":"`+next+`?page=2"}`)
				} else if loop {
					_, _ = io.WriteString(w, `{"value":[],"@odata.nextLink":"`+next+`?page=2"}`)
				} else {
					_, _ = io.WriteString(w, `{"value":[{"id":"2","name":"second","file":{}}]}`)
				}
			default:
				http.NotFound(w, r)
			}
		})
		d.folder = "scoped"
		entries, err := d.List(context.Background(), "")
		if loop {
			if err == nil || !strings.Contains(err.Error(), "repeated OneDrive continuation URL") {
				t.Fatalf("pagination loop error = %v", err)
			}
		} else if err != nil || len(entries) != 2 || entries[0].Path != "first" || entries[1].Path != "second" {
			t.Fatalf("entries = %+v, %v", entries, err)
		}
	}
}

// TestGraphErrorPaths preserves permissions and rejects wrong upload destinations.
func TestGraphErrorPaths(t *testing.T) {
	d := newTestBackend(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			switch {
			case strings.Contains(r.URL.Path, "bad-json"):
				_, _ = io.WriteString(w, "malformed")
			case strings.Contains(r.URL.Path, "denied"):
				w.WriteHeader(http.StatusForbidden)
			default:
				_, _ = io.WriteString(w, `{"id":"different","name":"renamed","file":{}}`)
			}
		case strings.HasSuffix(r.URL.Path, "/root:/folder"):
			_, _ = io.WriteString(w, `{"id":"folder","name":"folder","folder":{}}`)
		case strings.HasSuffix(r.URL.Path, "/root:/source"):
			_, _ = io.WriteString(w, `{"id":"source","name":"source","file":{}}`)
		case strings.HasSuffix(r.URL.Path, "/root:/large"):
			_, _ = io.WriteString(w, `{"id":"large","name":"large","size":250000001,"file":{}}`)
		case strings.HasSuffix(r.URL.Path, "/root:/link"):
			_, _ = io.WriteString(w, `{"id":"link","remoteItem":{}}`)
		case strings.HasSuffix(r.URL.Path, "/root:/bad-id"):
			_, _ = io.WriteString(w, `{"file":{}}`)
		case strings.HasSuffix(r.URL.Path, "/root:/private") || strings.HasSuffix(r.URL.Path, "/items/source/content"):
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		want error
		run  func() error
	}{
		{"list a file", storagecore.ErrForbidden, func() error { _, err := d.List(ctx, "source"); return err }},
		{"list missing directory", storagecore.ErrNotFound, func() error { _, err := d.List(ctx, "missing"); return err }},
		{"read a folder", storagecore.ErrForbidden, func() error { _, err := d.Get(ctx, "folder"); return err }},
		{"overwrite a folder", storagecore.ErrForbidden, func() error { return d.Put(ctx, "folder", nil) }},
		{"denied lookup", storagecore.ErrForbidden, func() error { return d.Put(ctx, "private", nil) }},
		{"denied upload", storagecore.ErrForbidden, func() error { return d.Put(ctx, "denied", nil) }},
		{"different destination", storagecore.ErrConflict, func() error { return d.Put(ctx, "expected", nil) }},
		{"create below a missing parent", storagecore.ErrNotFound, func() error { return d.MakeDir(ctx, "missing/child") }},
		{"create below a file", storagecore.ErrForbidden, func() error { return d.MakeDir(ctx, "source/child") }},
		{"delete missing item", storagecore.ErrNotFound, func() error { return d.Delete(ctx, "missing") }},
		{"delete folder", storagecore.ErrUnsupported, func() error { return d.Delete(ctx, "folder") }},
		{"copy missing file", storagecore.ErrNotFound, func() error { return d.Copy(ctx, "missing", "destination") }},
		{"copy over upload limit", storagecore.ErrUnsupported, func() error { return d.Copy(ctx, "large", "destination") }},
		{"copy denied download", storagecore.ErrForbidden, func() error { return d.Copy(ctx, "source", "destination") }},
		{"move missing source", storagecore.ErrNotFound, func() error { return d.Move(ctx, "missing", "destination") }},
		{"move to missing parent", storagecore.ErrNotFound, func() error { return d.Move(ctx, "source", "missing/child") }},
		{"move below a file", storagecore.ErrForbidden, func() error { return d.Move(ctx, "folder", "source/child") }},
		{"remote item", storagecore.ErrUnsupported, func() error { _, err := d.Stat(ctx, "link"); return err }},
		{"malformed upload", nil, func() error { return d.Put(ctx, "bad-json", nil) }},
		{"missing ID", nil, func() error { _, err := d.Stat(ctx, "bad-id"); return err }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); err == nil || (tc.want != nil && !errors.Is(err, tc.want)) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
}

// TestGraphSetup validates credentials and accepts default Microsoft endpoints without live I/O.
func TestGraphSetup(t *testing.T) {
	for _, cfg := range []Config{{}, {Endpoint: "http://private.example", TokenSource: testToken}} {
		if _, err := New(context.Background(), cfg); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid setup = %v", err)
		}
	}
	cfg := Config{TokenSource: testToken}
	if _, err := New(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := open(ctx, cfg.ResolvedConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled setup = %v", err)
	}
}

// TestCopyRejectsChangedSourceSize keeps an inconsistent download from replacing the destination.
func TestCopyRejectsChangedSourceSize(t *testing.T) {
	for _, tc := range []struct {
		size    string
		content string
	}{
		{size: "2", content: "larger than expected"},
		{size: "8", content: "small"},
		{size: "-1"},
	} {
		t.Run(tc.size, func(t *testing.T) {
			var lookups atomic.Int32
			d := newTestBackend(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/drives/library/root:/source":
					lookups.Add(1)
					_, _ = io.WriteString(w, `{"id":"source-id","name":"source","size":`+tc.size+`,"file":{}}`)
				case "/drives/library/items/source-id/content":
					_, _ = io.WriteString(w, tc.content)
				default:
					t.Errorf("unexpected request after source changed: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			if err := d.Copy(context.Background(), "source", "destination"); !errors.Is(err, storagecore.ErrConflict) {
				t.Fatalf("Copy error = %v", err)
			}
			if got := lookups.Load(); got != 1 {
				t.Fatalf("source lookups = %d, want one", got)
			}
		})
	}
}
