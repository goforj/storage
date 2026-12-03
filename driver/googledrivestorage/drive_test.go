package googledrivestorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goforj/storage/storagecore"
)

// TestResumableUpload verifies initiation and data transfer for files above the multipart limit.
func TestResumableUpload(t *testing.T) {
	content := bytes.Repeat([]byte("a"), 5_000_001)
	received := make(chan bool, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/drive/v3/files":
			_, _ = w.Write([]byte(`{"files":[]}`))
		case "/upload/drive/v3/files":
			if r.Method != http.MethodPost || r.URL.Query().Get("uploadType") != "resumable" ||
				r.Header.Get("X-Upload-Content-Length") != "5000001" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.Header().Set("Location", "http://"+r.Host+"/upload/session")
		case "/upload/session":
			payload, err := io.ReadAll(io.LimitReader(r.Body, int64(len(content))+1))
			received <- r.Method == http.MethodPut && r.ContentLength == int64(len(content)) && err == nil && bytes.Equal(payload, content)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	disk, err := New(context.Background(), Config{Endpoint: server.URL, TokenSource: func(context.Context) (string, error) { return "fixture", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Put(context.Background(), "large-file", content); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-received:
		if !ok {
			t.Fatal("resumable session received an incorrect request")
		}
	default:
		t.Fatal("the client never sent upload data")
	}
}

// TestRequiresTokenSource verifies that authentication is configured before any provider I/O.
func TestRequiresTokenSource(t *testing.T) {
	if _, err := New(context.Background(), Config{}); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("missing token source: %v", err)
	}
}

// TestSharedDrivePagination checks scope parameters and rejects incomplete or ambiguous results.
func TestSharedDrivePagination(t *testing.T) {
	for _, tc := range []struct {
		name    string
		first   string
		next    string
		want    error
		message string
	}{
		{name: "duplicate across pages", first: `{"files":[{"id":"1","name":"doc"}],"nextPageToken":"next"}`, next: `{"files":[{"id":"2","name":"doc"}]}`, want: storagecore.ErrConflict},
		{name: "incomplete search", first: `{"incompleteSearch":true}`, want: storagecore.ErrConflict},
		{name: "missing ID", first: `{"files":[{"name":"doc"}]}`, message: "omitted a file ID"},
		{name: "repeated token", first: `{"nextPageToken":"again"}`, next: `{"nextPageToken":"again"}`, message: "repeated Google Drive page token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if q.Get("driveId") != "shared-drive" || q.Get("corpora") != "drive" ||
					q.Get("q") != "'folder-id' in parents and trashed = false and name = 'doc'" {
					http.Error(w, "incorrect search scope", http.StatusBadRequest)
					return
				}
				body := tc.first
				if q.Get("pageToken") != "" {
					body = tc.next
				}
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(server.Close)
			disk, err := New(context.Background(), Config{Endpoint: server.URL, FolderID: "folder-id", SharedDriveID: "shared-drive", TokenSource: demoToken})
			if err != nil {
				t.Fatal(err)
			}
			_, err = disk.Stat(context.Background(), "doc")
			if err == nil || (tc.want != nil && !errors.Is(err, tc.want)) ||
				(tc.message != "" && !strings.Contains(err.Error(), tc.message)) {
				t.Fatalf("Stat error = %v", err)
			}
		})
	}
}

// demoToken supplies an in-process test credential.
func demoToken(context.Context) (string, error) { return "fixture", nil }

// TestDrivePreservesNativeDocuments exercises rejection before destructive operations.
func TestDrivePreservesNativeDocuments(t *testing.T) {
	var mutations atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mutations.Add(1)
			http.Error(w, "unexpected mutation", http.StatusBadRequest)
			return
		}
		const doc = `{"id":"doc-id","name":"doc","mimeType":"application/vnd.google-apps.document"}`
		const file = `{"id":"file-id","name":"file","mimeType":"text/plain"}`
		switch {
		case r.URL.Path == "/drive/v3/files/file-id":
			http.Error(w, "denied", http.StatusForbidden)
		case strings.Contains(r.URL.Query().Get("q"), "name = 'file'"):
			_, _ = io.WriteString(w, `{"files":[`+file+`]}`)
		default:
			_, _ = io.WriteString(w, `{"files":[`+doc+`]}`)
		}
	}))
	t.Cleanup(server.Close)
	client, err := storagecore.NewRemoteHTTP(server.URL, storagecore.RemoteBearer(tokenSource()), false)
	if err != nil {
		t.Fatal(err)
	}
	d := &backend{http: client, root: "root"}
	ctx := context.Background()
	if _, err := d.Get(ctx, "file"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("media permission error = %v", err)
	}
	for _, check := range []func() error{
		func() error { _, err := d.Stat(ctx, "doc"); return err },
		func() error { _, err := d.Get(ctx, "doc"); return err },
		func() error { return d.Put(ctx, "doc", nil) },
		func() error { return d.Delete(ctx, "doc") },
		func() error { return d.Copy(ctx, "doc", "other") },
		func() error { return d.Move(ctx, "doc", "other") },
	} {
		if err := check(); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("native document operation = %v", err)
		}
	}
	if entries, err := d.List(ctx, ""); err != nil || len(entries) != 0 {
		t.Fatalf("list exposed native documents: %v, %v", entries, err)
	}
	if count := mutations.Load(); count != 0 {
		t.Fatalf("attempted %d unsupported mutations", count)
	}
}

// tokenSource returns a stable test fixture source.
func tokenSource() *storagecore.RemoteTokenSource {
	source := storagecore.RemoteTokenSource(demoToken)
	return &source
}

// TestDriveConfiguration validates setup without contacting a live provider.
func TestDriveConfiguration(t *testing.T) {
	cfg := Config{TokenSource: demoToken}
	if _, err := New(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := open(ctx, cfg.ResolvedConfig()); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled setup = %v", err)
	}
	cfg.Endpoint = "http://unsafe.example"
	if _, err := New(context.Background(), cfg); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("invalid endpoint = %v", err)
	}
}

// TestDriveMutationDestinations checks that moves use stable folder IDs and preserve occupied names.
func TestDriveMutationDestinations(t *testing.T) {
	var moves atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/drive/v3/files/file-id":
			q := r.URL.Query()
			if q.Get("addParents") != "dest-id" || q.Get("removeParents") != "source-id" {
				t.Errorf("incorrect move parents: %s", q)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			moves.Add(1)
		case r.Method == http.MethodGet && r.URL.Path == "/drive/v3/files":
			q := r.URL.Query().Get("q")
			switch {
			case strings.Contains(q, "name = 'denied'") || q == "'dest-id' in parents and trashed = false":
				w.WriteHeader(http.StatusForbidden)
			case strings.Contains(q, "'root' in parents") && strings.Contains(q, "name = 'source'"):
				_, _ = io.WriteString(w, `{"files":[{"id":"source-id","name":"source","mimeType":"application/vnd.google-apps.folder"}]}`)
			case strings.Contains(q, "'root' in parents") && strings.Contains(q, "name = 'dest'"):
				_, _ = io.WriteString(w, `{"files":[{"id":"dest-id","name":"dest","mimeType":"application/vnd.google-apps.folder"}]}`)
			case strings.Contains(q, "'source-id' in parents") && strings.Contains(q, "name = 'file'"):
				_, _ = io.WriteString(w, `{"files":[{"id":"file-id","name":"file","mimeType":"text/plain"}]}`)
			case strings.Contains(q, "'dest-id' in parents") && strings.Contains(q, "name = 'taken'"):
				_, _ = io.WriteString(w, `{"files":[{"id":"existing-id","name":"taken","mimeType":"text/plain"}]}`)
			default:
				_, _ = io.WriteString(w, `{"files":[]}`)
			}
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	client, err := storagecore.NewRemoteHTTP(server.URL, storagecore.RemoteBearer(tokenSource()), false)
	if err != nil {
		t.Fatal(err)
	}
	d := &backend{http: client, root: "root"}
	ctx := context.Background()
	for _, tc := range []struct {
		name string
		run  func() error
		want error
	}{
		{name: "failed source copy", run: func() error { return d.Copy(ctx, "denied", "dest/new") }, want: storagecore.ErrForbidden},
		{name: "failed source move", run: func() error { return d.Move(ctx, "denied", "dest/new") }, want: storagecore.ErrForbidden},
		{name: "failed source delete", run: func() error { return d.Delete(ctx, "denied") }, want: storagecore.ErrForbidden},
		{name: "failed parent copy", run: func() error { return d.Copy(ctx, "source/file", "missing/new") }, want: storagecore.ErrNotFound},
		{name: "failed destination move", run: func() error { return d.Move(ctx, "source/file", "dest/denied") }, want: storagecore.ErrForbidden},
		{name: "occupied copy destination", run: func() error { return d.Copy(ctx, "source/file", "dest/taken") }, want: storagecore.ErrConflict},
		{name: "occupied move destination", run: func() error { return d.Move(ctx, "source/file", "dest/taken") }, want: storagecore.ErrConflict},
		{name: "occupied mkdir destination", run: func() error { return d.MakeDir(ctx, "dest/taken") }, want: storagecore.ErrConflict},
		{name: "mkdir below file", run: func() error { return d.MakeDir(ctx, "source/file/new") }, want: storagecore.ErrForbidden},
		{name: "missing mkdir parent", run: func() error { return d.MakeDir(ctx, "missing/new") }, want: storagecore.ErrNotFound},
		{name: "put below missing parent", run: func() error { return d.Put(ctx, "missing/new", nil) }, want: storagecore.ErrNotFound},
		{name: "list below missing parent", run: func() error { _, err := d.List(ctx, "missing"); return err }, want: storagecore.ErrNotFound},
		{name: "list below file", run: func() error { _, err := d.List(ctx, "source/file"); return err }, want: storagecore.ErrForbidden},
		{name: "list with denied children", run: func() error { _, err := d.List(ctx, "dest"); return err }, want: storagecore.ErrForbidden},
		{name: "move across folders", run: func() error { return d.Move(ctx, "source/file", "dest/new") }, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.run(); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}
	if count := moves.Load(); count != 1 {
		t.Fatalf("sent %d update requests, want one", count)
	}
}

// TestDriveDestinationLock preserves independent writes and honors a queued writer's deadline.
func TestDriveDestinationLock(t *testing.T) {
	ctx := context.Background()
	d := &backend{}
	report := destinationKey{parentID: "parent-id", name: "report"}
	release, err := d.lockDestination(ctx, report)
	if err != nil {
		t.Fatal(err)
	}
	other, err := d.lockDestination(ctx, destinationKey{parentID: "parent-id", name: "another-report"})
	if err != nil {
		t.Fatal(err)
	}
	other()

	wait, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if _, err := d.lockDestination(wait, report); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("queued writer error = %v", err)
	}
	if _, err := d.lockDestination(wait, destinationKey{parentID: "parent-id", name: "new"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expired writer error = %v", err)
	}

	started := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		close(started)
		done, err := d.lockDestination(ctx, report)
		if err == nil {
			done()
		}
		result <- err
	}()
	<-started
	release()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if len(d.destinations) != 0 {
		t.Fatal("released destinations were retained")
	}
}
