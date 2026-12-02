package storagecore

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestRemoteHTTPRedirects verifies that downloads never forward credentials to a different origin.
func TestRemoteHTTPRedirects(t *testing.T) {
	seen := make(chan string, 1)
	download := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen <- r.Header.Get("Authorization")
		_, _ = io.WriteString(w, "payload")
	}))
	t.Cleanup(download.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		http.Redirect(w, r, download.URL, http.StatusFound)
	}))
	t.Cleanup(api.Close)
	source := RemoteTokenSource(func(context.Context) (string, error) { return "fixture", nil })
	client, err := NewRemoteHTTP(api.URL, RemoteBearer(&source), true)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Request(context.Background(), http.MethodGet, client.URL("content"), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, readErr := io.ReadAll(resp.Body)
	if err := errors.Join(readErr, resp.Body.Close()); err != nil || string(body) != "payload" {
		t.Fatalf("download body=%q error=%v", body, err)
	}
	if received := <-seen; received != "" {
		t.Fatal("download redirect received a bearer credential")
	}
	if _, err := client.Request(context.Background(), http.MethodGet, download.URL, nil, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-origin pagination error = %v", err)
	}
	if _, err := client.Request(context.Background(), http.MethodDelete, client.URL("content"), nil, nil); err == nil {
		t.Fatal("mutation followed a redirect")
	}
}

// TestRemoteHTTPRejectsUnsafeEndpoints checks that remote credentials require safe endpoint URLs.
func TestRemoteHTTPRejectsUnsafeEndpoints(t *testing.T) {
	for _, endpoint := range []string{"", "http://example.com", "https://user@example.com", "https://example.com?q=private", "file:///tmp/foo"} {
		if _, err := NewRemoteHTTP(endpoint, nil, false); !errors.Is(err, ErrForbidden) {
			t.Fatalf("invalid remote endpoint error = %v", err)
		}
	}
}
