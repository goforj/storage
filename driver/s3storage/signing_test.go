package s3storage

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/goforj/storage/storagecore"
)

// TestSignedRequestScope verifies the drivers sign scoped paths and the requested duration.
func TestSignedRequestScope(t *testing.T) {
	disk, err := New(t.Context(), Config{Bucket: "bucket", Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test-secret", Prefix: "private", UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	signer := disk.(storagecore.RequestSigner)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for method, sign := range map[string]func(context.Context, string, time.Duration) (storagecore.SignedRequest, error){
		http.MethodGet: signer.SignDownload,
		http.MethodPut: signer.SignUpload,
	} {
		t.Run(method, func(t *testing.T) {
			signed, err := sign(t.Context(), "reports/this week.csv", 5*time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			parsed, err := url.Parse(signed.URL)
			if err != nil || parsed.Path != "/bucket/private/reports/this week.csv" || signed.Method != method ||
				parsed.Query().Get("X-Amz-Expires") != "300" || parsed.Query().Get("X-Amz-Signature") == "" || signed.Header.Get("Host") != "" {
				t.Fatalf("incorrect signing result: method %q, path %q, expiration %q", signed.Method, parsed.Path, parsed.Query().Get("X-Amz-Expires"))
			}
			for _, ttl := range []time.Duration{0, 1500 * time.Millisecond, 8 * 24 * time.Hour} {
				if _, err := sign(t.Context(), "report.txt", ttl); !errors.Is(err, storagecore.ErrForbidden) {
					t.Fatalf("expiry %s: %v", ttl, err)
				}
			}
			for _, path := range []string{"", "../outside"} {
				if _, err := sign(t.Context(), path, time.Minute); !errors.Is(err, storagecore.ErrForbidden) {
					t.Fatalf("sign %q: %v", path, err)
				}
			}
			if _, err := sign(canceled, "report.txt", time.Minute); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled sign: %v", err)
			}
		})
	}
}

// TestSigningHeadersAndErrors preserves required headers and returns signing failures to the caller.
func TestSigningHeadersAndErrors(t *testing.T) {
	provider := &v4.PresignedHTTPRequest{
		URL:    "https://objects.example.com/archive/report.csv",
		Method: http.MethodPut,
		SignedHeader: http.Header{
			"Host":         {"objects.example.com"},
			"Content-Type": {"text/csv"},
		},
	}
	signed := signedRequest(provider)
	if signed.Header.Get("Host") != "" || signed.Header.Get("Content-Type") != "text/csv" {
		t.Fatalf("unexpected client headers: %v", signed.Header)
	}
	signed.Header.Set("Content-Type", "text/plain")
	if provider.SignedHeader.Get("Content-Type") != "text/csv" || provider.SignedHeader.Get("Host") == "" {
		t.Fatal("projecting the headers changed the signer's headers")
	}

	failed := errors.New("credentials unavailable")
	d := &driver{bucket: "archive", presign: fakePresign{err: failed}}
	for _, sign := range []func(context.Context, string, time.Duration) (storagecore.SignedRequest, error){d.SignDownload, d.SignUpload} {
		if request, err := sign(t.Context(), "report.csv", time.Minute); !errors.Is(err, failed) || request.URL != "" {
			t.Fatalf("request URL present: %t, signing error: %v", request.URL != "", err)
		}
	}
}
