package s3storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

// TestCursorPageMakesOneRequest verifies the SDK request and opaque token handoff.
func TestCursorPageMakesOneRequest(t *testing.T) {
	var requests atomic.Int32
	const cursor = "next+/="
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		query := r.URL.Query()
		for key, want := range map[string]string{
			"prefix": "tenant/docs/", "delimiter": "/", "max-keys": "3", "encoding-type": "url",
		} {
			if got := query.Get(key); got != want {
				t.Errorf("%s = %q, want %q", key, got, want)
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		switch got := query.Get("continuation-token"); got {
		case "":
			io.WriteString(w, `<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>true</IsTruncated><NextContinuationToken>next+/=</NextContinuationToken><Contents><Key>tenant/docs/</Key><Size>0</Size></Contents></ListBucketResult>`)
		case cursor:
			io.WriteString(w, `<ListBucketResult><EncodingType>url</EncodingType><IsTruncated>false</IsTruncated><CommonPrefixes><Prefix>tenant/docs/same/</Prefix></CommonPrefixes><Contents><Key>tenant/docs/same</Key><Size>7</Size></Contents><Contents><Key>tenant/docs/plus%2B%252F</Key><Size>5</Size></Contents></ListBucketResult>`)
		default:
			t.Errorf("unexpected continuation token %q", got)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	disk, err := New(t.Context(), Config{
		Region: "us-east-1", Bucket: "fixture", Endpoint: server.URL,
		AccessKeyID: "fixture", SecretAccessKey: "fixture", UsePathStyle: true, Prefix: "tenant",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = disk.Close() })
	pager := disk.(storagecore.CursorStorage)

	first, err := pager.ListCursorPage(t.Context(), "docs", "", 3)
	if err != nil || len(first.Entries) != 0 || first.NextCursor != cursor || requests.Load() != 1 {
		t.Fatalf("first page = %+v, %v, %d requests", first, err, requests.Load())
	}
	second, err := pager.ListCursorPage(t.Context(), "docs", first.NextCursor, 3)
	want := []storagecore.Entry{{Path: "docs/plus+%2F", Size: 5}, {Path: "docs/same", IsDir: true}, {Path: "docs/same", Size: 7}}
	if err != nil || !slices.Equal(second.Entries, want) || second.NextCursor != "" || requests.Load() != 2 {
		t.Fatalf("second page = %+v, %v, %d requests", second, err, requests.Load())
	}
}

// TestCursorPageValidatesRequest checks rejected limits and paths before network I/O.
func TestCursorPageValidatesRequest(t *testing.T) {
	client := &fakeS3{}
	disk := &driver{client: client}
	for _, tc := range []struct {
		path  string
		limit int
	}{{"docs", 0}, {"docs", 1001}, {"../docs", 1}} {
		if _, err := disk.ListCursorPage(nil, tc.path, "", tc.limit); !errors.Is(err, storagecore.ErrForbidden) {
			t.Errorf("path %q, limit %d: %v", tc.path, tc.limit, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := disk.ListCursorPage(ctx, "", "", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled listing: %v", err)
	}
	if len(client.listInputs) != 0 {
		t.Fatal("invalid request reached the provider")
	}
}

// TestCursorPageRejectsInvalidResponses checks that malformed pages never return partial results.
func TestCursorPageRejectsInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name, cursor string
		page         *s3.ListObjectsV2Output
		want         error
	}{
		{
			name: "oversized page",
			page: &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("docs/a")}, {Key: aws.String("docs/b")}}},
		},
		{
			name: "missing next cursor",
			page: &s3.ListObjectsV2Output{IsTruncated: aws.Bool(true)},
		},
		{
			name: "repeated next cursor", cursor: "repeat",
			page: &s3.ListObjectsV2Output{IsTruncated: aws.Bool(true), NextContinuationToken: aws.String("repeat")},
		},
		{
			name: "outside requested directory",
			page: &s3.ListObjectsV2Output{CommonPrefixes: []types.CommonPrefix{{Prefix: aws.String("other/path/")}}},
			want: storagecore.ErrUnsupported,
		},
		{
			name: "nested file",
			page: &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("docs/nested/file")}}},
			want: storagecore.ErrUnsupported,
		},
		{
			name: "invalid logical path",
			page: &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("docs/file ")}}},
			want: storagecore.ErrUnsupported,
		},
		{
			name: "malformed URL encoding",
			page: &s3.ListObjectsV2Output{EncodingType: types.EncodingTypeUrl, Contents: []types.Object{{Key: aws.String("docs/%z")}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			disk := &driver{client: &fakeS3{listOut: tc.page}}
			page, err := disk.ListCursorPage(t.Context(), "docs", tc.cursor, 1)
			if err == nil || tc.want != nil && !errors.Is(err, tc.want) || page.Entries != nil || page.NextCursor != "" {
				t.Fatalf("invalid response returned %+v, %v", page, err)
			}
		})
	}
}

// TestCursorPagePropagatesErrors preserves the backend error and observes cancellation on response.
func TestCursorPagePropagatesErrors(t *testing.T) {
	failure := errors.New("provider error")
	client := &fakeS3{listErr: failure}
	disk := &driver{client: client}
	if _, err := disk.ListCursorPage(t.Context(), "", "", 1); !errors.Is(err, failure) {
		t.Fatalf("listing error = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	client.listErr = nil
	client.listHook = cancel
	if _, err := disk.ListCursorPage(ctx, "", "", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled response error = %v", err)
	}
}

// benchmarkCursorClient models provider page sizes without introducing network timing.
type benchmarkCursorClient struct {
	fakeS3
	objects  []types.Object
	requests int
}

// ListObjectsV2 returns a slice of a fixed dataset and records each backend request.
func (c *benchmarkCursorClient) ListObjectsV2(_ context.Context, input *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	c.requests++
	start := 0
	if token := aws.ToString(input.ContinuationToken); token != "" {
		var err error
		start, err = strconv.Atoi(token)
		if err != nil {
			return nil, err
		}
	}
	limit := 1000
	if input.MaxKeys != nil {
		limit = int(*input.MaxKeys)
	}
	end := min(start+limit, len(c.objects))
	page := &s3.ListObjectsV2Output{Contents: c.objects[start:end]}
	if end < len(c.objects) {
		page.IsTruncated = aws.Bool(true)
		page.NextContinuationToken = aws.String(strconv.Itoa(end))
	}
	return page, nil
}

// BenchmarkS3FirstListingPage compares the same 50 logical results from a 100,000-key prefix.
func BenchmarkS3FirstListingPage(b *testing.B) {
	objects := make([]types.Object, 100_000)
	for i := range objects {
		objects[i] = types.Object{Key: aws.String(fmt.Sprintf("docs/%06d.txt", i)), Size: aws.Int64(10)}
	}
	const limit = 50
	b.Run("Offset", func(b *testing.B) {
		client := &benchmarkCursorClient{objects: objects}
		disk := &driver{client: client}
		for b.Loop() {
			page, err := disk.ListPage(context.Background(), "docs", 0, limit)
			if err != nil || len(page.Entries) != limit {
				b.Fatalf("ListPage: got %d entries, %v", len(page.Entries), err)
			}
		}
		b.ReportMetric(float64(client.requests)/float64(b.N), "requests/op")
	})
	b.Run("Cursor", func(b *testing.B) {
		client := &benchmarkCursorClient{objects: objects}
		disk := &driver{client: client}
		for b.Loop() {
			page, err := disk.ListCursorPage(context.Background(), "docs", "", limit)
			if err != nil || len(page.Entries) != limit || page.NextCursor == "" {
				b.Fatalf("ListCursorPage: got %d entries, %v", len(page.Entries), err)
			}
		}
		b.ReportMetric(float64(client.requests)/float64(b.N), "requests/op")
	})
}
