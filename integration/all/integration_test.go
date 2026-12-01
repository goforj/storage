//go:build integration

package all

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
)

// integrationDriverEnabled runs every registered fixture by default and matches explicit selectors case-insensitively.
func integrationDriverEnabled(name string) bool {
	selection := strings.TrimSpace(os.Getenv("INTEGRATION_DRIVER"))
	if selection == "" || strings.EqualFold(selection, "all") {
		return true
	}
	for _, part := range strings.Split(selection, ",") {
		if strings.EqualFold(strings.TrimSpace(part), name) {
			return true
		}
	}
	return false
}

// TestIntegrationDriverSelection keeps default and explicit fixture selection in sync.
func TestIntegrationDriverSelection(t *testing.T) {
	for _, tc := range []struct {
		selection string
		driver    string
		want      bool
	}{
		{driver: "azureblob", want: true},
		{driver: "smb", want: true},
		{selection: " ALL ", driver: "new-driver", want: true},
		{selection: " AzureBlob, smb ", driver: "azureblob", want: true},
		{selection: " AzureBlob, smb ", driver: "smb", want: true},
		{selection: "local", driver: "smb", want: false},
	} {
		t.Setenv("INTEGRATION_DRIVER", tc.selection)
		if got := integrationDriverEnabled(tc.driver); got != tc.want {
			t.Errorf("selection %q, driver %q = %t, want %t", tc.selection, tc.driver, got, tc.want)
		}
	}
}

type unavailableResponse struct{}

// Error describes the fixture's temporary startup failure.
func (unavailableResponse) Error() string { return "fixture unavailable" }

// HTTPStatusCode reports the temporary service status returned by RustFS.
func (unavailableResponse) HTTPStatusCode() int { return http.StatusServiceUnavailable }

// TestRustFSReadiness retries temporary responses and preserves permanent errors.
func TestRustFSReadiness(t *testing.T) {
	calls := 0
	if err := waitForRustFSBucket(context.Background(), func(context.Context) error {
		calls++
		if calls == 1 {
			return unavailableResponse{}
		}
		return nil
	}); err != nil || calls != 2 {
		t.Fatalf("readiness attempts = %d, error = %v", calls, err)
	}
	permanent := errors.New("invalid credentials")
	if err := waitForRustFSBucket(context.Background(), func(context.Context) error { return permanent }); err != permanent {
		t.Fatalf("permanent error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForRustFSBucket(ctx, func(context.Context) error { return unavailableResponse{} }); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled readiness error = %v", err)
	}
}
