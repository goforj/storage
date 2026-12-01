//go:build integration

package all

import (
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
