package googledrivestorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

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
	disk, err := New(Config{Endpoint: server.URL, TokenSource: func(context.Context) (string, error) { return "fixture", nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Put("large-file", content); err != nil {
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
	if _, err := New(Config{}); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("missing token source: %v", err)
	}
}
