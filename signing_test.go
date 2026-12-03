package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

type signingDisk struct {
	stubFS
}

// SignDownload returns its path and expiry to verify dispatch.
func (signingDisk) SignDownload(_ context.Context, path string, ttl time.Duration) (SignedRequest, error) {
	return SignedRequest{Method: "GET", URL: path + " " + ttl.String()}, nil
}

// SignUpload returns its path and expiry to verify dispatch.
func (signingDisk) SignUpload(_ context.Context, path string, ttl time.Duration) (SignedRequest, error) {
	return SignedRequest{Method: "PUT", URL: path + " " + ttl.String()}, nil
}

// TestSigningDispatch covers optional support and ensures canceled calls never reach the driver.
func TestSigningDispatch(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for method, sign := range map[string]func(context.Context, Storage, string, time.Duration) (SignedRequest, error){
		"GET": SignDownload,
		"PUT": SignUpload,
	} {
		t.Run(method, func(t *testing.T) {
			got, err := sign(t.Context(), signingDisk{}, "reports/today.csv", time.Minute)
			if err != nil || got.Method != method || got.URL != "reports/today.csv 1m0s" {
				t.Fatalf("sign: %+v, %v", got, err)
			}
			if _, err := sign(canceled, signingDisk{}, "file", time.Minute); !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel: %v", err)
			}
			if _, err := sign(t.Context(), stubFS{}, "file", time.Minute); !errors.Is(err, ErrUnsupported) {
				t.Fatalf("unsupported: %v", err)
			}
		})
	}
}
