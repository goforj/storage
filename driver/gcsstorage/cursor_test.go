package gcsstorage

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	storageapi "google.golang.org/api/storage/v1"

	"github.com/goforj/storage/storagecore"
)

// TestCursorPageRequests verifies that a short page or directory marker never triggers a second call.
func TestCursorPageRequests(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	const firstToken = "next+opaque/="
	const secondToken = "another opaque token=="
	replies := []struct {
		token, body string
	}{
		{"", `{"nextPageToken":"next+opaque/=","items":[{"name":"tenant/reports/","size":"0"}]}`},
		{firstToken, `{"nextPageToken":"another opaque token==","items":[{"name":"tenant/reports/archive","size":"4"}],"prefixes":["tenant/reports/archive/"]}`},
		{secondToken, `{"items":[{"name":"tenant/reports/z.csv","size":"12"}]}`},
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(calls.Add(1)) - 1
		if i >= len(replies) {
			t.Error("received an unexpected extra list request")
			http.Error(w, "too many list requests", http.StatusBadRequest)
			return
		}
		query := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/storage/v1/b/bucket/o" ||
			query.Get("prefix") != "tenant/reports/" || query.Get("delimiter") != "/" ||
			query.Get("maxResults") != strconv.Itoa(10) || query.Get("pageToken") != replies[i].token ||
			query.Get("fields") != "nextPageToken,prefixes,items(name,size)" {
			t.Errorf("unexpected GCS request: %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, replies[i].body)
	}))
	defer server.Close()
	disk, err := New(t.Context(), Config{Bucket: "bucket", Prefix: "tenant", Endpoint: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	pager := disk.(storagecore.CursorStorage)
	for i, want := range []struct {
		token   string
		entries []storagecore.Entry
	}{
		{firstToken, nil},
		{secondToken, []storagecore.Entry{{Path: "reports/archive", IsDir: true}, {Path: "reports/archive", Size: 4}}},
		{"", []storagecore.Entry{{Path: "reports/z.csv", Size: 12}}},
	} {
		page, err := pager.ListCursorPage(t.Context(), "reports", replies[i].token, 10)
		if err != nil || page.NextCursor != want.token || !slices.Equal(page.Entries, want.entries) {
			t.Fatalf("page %d: %+v, %v", i+1, page, err)
		}
		if count := calls.Load(); count != int32(i+1) {
			t.Fatalf("page %d sent %d total listing calls", i+1, count)
		}
	}
}

// TestCursorPageRejectsInvalidResponses checks namespace safety and pagination progress.
func TestCursorPageRejectsInvalidResponses(t *testing.T) {
	t.Setenv("STORAGE_EMULATOR_HOST", "")
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"null response", `null`, "no listing response", http.StatusOK},
		{"outside prefix", `{"items":[{"name":"tenant/other/a.csv","size":"0"}]}`, "immediate child", http.StatusOK},
		{"nested prefix", `{"prefixes":["tenant/reports/nested/folder/"]}`, "immediate child", http.StatusOK},
		{"invalid logical name", `{"items":[{"name":"tenant/reports/..","size":"0"}]}`, "portable storage path", http.StatusOK},
		{"too many entries", `{"prefixes":["tenant/reports/a/","tenant/reports/b/"]}`, "page limit", http.StatusOK},
		{"repeated token", `{"nextPageToken":"resume"}`, "did not advance", http.StatusOK},
		{"oversized object", `{"items":[{"name":"tenant/reports/a.csv","size":"9223372036854775808"}]}`, "invalid GCS listing item", http.StatusOK},
		{"missing object", `{"items":[null]}`, "invalid GCS listing item", http.StatusOK},
		{"provider failure", `{"error":{"message":"invalid page token"}}`, "invalid page token", http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			disk, err := New(t.Context(), Config{Bucket: "bucket", Prefix: "tenant", Endpoint: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			page, err := disk.(storagecore.CursorStorage).ListCursorPage(t.Context(), "reports", "resume", 1)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(page.Entries) != 0 || page.NextCursor != "" || calls.Load() != 1 {
				t.Fatalf("page = %+v, error = %v, calls = %d, expected %q", page, err, calls.Load(), tc.want)
			}
		})
	}
}

// TestCursorPageValidation checks that invalid input never starts a provider request.
func TestCursorPageValidation(t *testing.T) {
	d := &driver{}
	for _, limit := range []int{-1, 0, 1001} {
		if _, err := d.ListCursorPage(t.Context(), "", "", limit); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("limit %d: %v", limit, err)
		}
	}
	if _, err := d.ListCursorPage(t.Context(), "../outside", "", 1); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("invalid path: %v", err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := d.ListCursorPage(canceled, "", "", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request: %v", err)
	}
	d.closed.Store(true)
	if _, err := d.ListCursorPage(t.Context(), "", "", 1); err == nil {
		t.Fatal("closed disk accepted cursor request")
	}
}

// TestCursorPageEmulatorEndpoint verifies the ambient emulator and explicit overrides use the original endpoint rules.
func TestCursorPageEmulatorEndpoint(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/storage/v1/b/bucket/o" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected emulator request for %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"items":[{"name":"report.csv","size":"0"}]}`)
	}))
	defer server.Close()
	for _, tc := range []struct{ name, ambient, endpoint string }{
		{"ambient host", strings.TrimPrefix(server.URL, "http://"), ""},
		{"configured endpoint overrides ambient", "127.0.0.1:1", server.URL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("STORAGE_EMULATOR_HOST", tc.ambient)
			disk, err := New(t.Context(), Config{Bucket: "bucket", Endpoint: tc.endpoint})
			if err != nil {
				t.Fatal(err)
			}
			defer disk.Close()
			page, err := disk.(storagecore.CursorStorage).ListCursorPage(t.Context(), "", "", 1)
			if err != nil || !slices.Equal(page.Entries, []storagecore.Entry{{Path: "report.csv"}}) {
				t.Fatalf("emulator page = %+v, error = %v", page, err)
			}
		})
	}
}

type cancelCursorClient struct {
	fakeGCSClient
	cancel context.CancelFunc
}

// ListObjectsPage delivers a provider response after the caller cancels the request.
func (c cancelCursorClient) ListObjectsPage(context.Context, string, string, string, int) (*storageapi.Objects, error) {
	c.cancel()
	return &storageapi.Objects{Prefixes: []string{"folder/"}}, nil
}

// TestCursorPageCancellationDiscardsResponse prevents reporting a page after cancellation.
func TestCursorPageCancellationDiscardsResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &driver{client: cancelCursorClient{cancel: cancel}}
	page, err := d.ListCursorPage(ctx, "", "", 1)
	if !errors.Is(err, context.Canceled) || len(page.Entries) != 0 {
		t.Fatalf("page = %+v, error = %v", page, err)
	}
}
