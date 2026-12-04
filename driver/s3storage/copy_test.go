package s3storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

// TestS3MultipartCopyProtocol exercises large moves without transferring object bytes through the app.
func TestS3MultipartCopyProtocol(t *testing.T) {
	const size = 6<<30 + 7
	const etag = `"observed"`
	const version = "revision+/="
	const source = "/bucket/scope/source"
	const destination = "/bucket/scope/archive"
	for _, test := range []struct {
		name      string
		failPhase string
	}{
		{name: "complete"},
		{name: "tags denied", failPhase: "tags"},
		{name: "initiation failed", failPhase: "initiate"},
		{name: "initiation omitted upload ID", failPhase: "no-upload-id"},
		{name: "part rejected", failPhase: "part"},
		{name: "part omitted ETag", failPhase: "no-etag"},
		{name: "completion rejected", failPhase: "complete"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mu sync.Mutex
			var ranges []string
			var deleted, aborted, completed bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				query := r.URL.Query()
				switch {
				case r.Method == http.MethodHead && r.URL.Path == source:
					w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
					w.Header().Set("ETag", etag)
					w.Header().Set("x-amz-version-id", version)
					w.Header().Set("Content-Type", "application/x-fixture")
					w.Header().Set("Cache-Control", "private")
					w.Header().Set("x-amz-meta-owner", "fixture")
				case r.Method == http.MethodGet && r.URL.Path == source && query.Has("tagging"):
					if query.Get("versionId") != version {
						t.Errorf("tag version = %q", query.Get("versionId"))
					}
					if test.failPhase == "tags" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					_, _ = io.WriteString(w, "<Tagging><TagSet><Tag><Key>project</Key><Value>report set</Value></Tag></TagSet></Tagging>")
				case r.Method == http.MethodPost && r.URL.Path == destination && query.Has("uploads"):
					if r.Header.Get("Content-Type") != "application/x-fixture" ||
						r.Header.Get("Cache-Control") != "private" ||
						r.Header.Get("x-amz-meta-owner") != "fixture" ||
						r.Header.Get("x-amz-tagging") != "project=report+set" {
						t.Errorf("destination metadata = %v", r.Header)
					}
					if test.failPhase == "initiate" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					if test.failPhase == "no-upload-id" {
						_, _ = io.WriteString(w, "<InitiateMultipartUploadResult/>")
						return
					}
					_, _ = io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>fixture</UploadId></InitiateMultipartUploadResult>")
				case r.Method == http.MethodPut && r.URL.Path == destination && query.Has("partNumber"):
					if r.Header.Get("x-amz-copy-source") != "bucket/scope%2Fsource?versionId=revision%2B%2F%3D" ||
						r.Header.Get("x-amz-copy-source-if-match") != etag ||
						query.Get("uploadId") != "fixture" ||
						query.Get("partNumber") != strconv.Itoa(len(ranges)+1) {
						t.Errorf("copy part request = %s %v", r.URL, r.Header)
					}
					ranges = append(ranges, r.Header.Get("x-amz-copy-source-range"))
					if test.failPhase == "part" {
						w.WriteHeader(http.StatusPreconditionFailed)
						return
					}
					if test.failPhase == "no-etag" {
						_, _ = io.WriteString(w, "<CopyPartResult/>")
						return
					}
					_, _ = io.WriteString(w, "<CopyPartResult><ETag>part-etag</ETag><ChecksumCRC32>part-checksum</ChecksumCRC32></CopyPartResult>")
				case r.Method == http.MethodPost && r.URL.Path == destination && query.Get("uploadId") == "fixture":
					body, err := io.ReadAll(r.Body)
					if err != nil || strings.Count(string(body), "<ETag>part-etag</ETag>") != len(ranges) ||
						strings.Count(string(body), "<ChecksumCRC32>part-checksum</ChecksumCRC32>") != len(ranges) {
						t.Errorf("completion body = %q, %v", body, err)
					}
					if test.failPhase == "complete" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					completed = true
					_, _ = io.WriteString(w, "<CompleteMultipartUploadResult><ETag>copied</ETag></CompleteMultipartUploadResult>")
				case r.Method == http.MethodDelete && r.URL.Path == destination && query.Get("uploadId") == "fixture":
					aborted = true
					w.WriteHeader(http.StatusNoContent)
				case r.Method == http.MethodDelete && r.URL.Path == source:
					if !completed || r.Header.Get("If-Match") != etag || query.Has("versionId") {
						t.Errorf("source delete before completion or lost precondition")
					}
					deleted = true
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected provider request %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			disk, err := New(t.Context(), Config{
				Bucket: "bucket", Prefix: "scope", Region: "us-east-1", Endpoint: server.URL,
				UsePathStyle: true, AccessKeyID: "fixture", SecretAccessKey: "fixture",
			})
			if err != nil {
				t.Fatal(err)
			}
			err = disk.Move(t.Context(), "source", "archive")
			mu.Lock()
			defer mu.Unlock()
			wantSuccess := test.failPhase == ""
			wantAbort := test.failPhase == "part" || test.failPhase == "no-etag" || test.failPhase == "complete"
			if (err == nil) != wantSuccess || deleted != wantSuccess || aborted != wantAbort {
				t.Fatalf("move = %v, source deleted %t, upload aborted %t", err, deleted, aborted)
			}
			if wantSuccess {
				const count = 13
				if len(ranges) != count {
					t.Fatalf("copied %d parts, want %d", len(ranges), count)
				}
				for i, got := range ranges {
					start := int64(i) * preferredCopyPart
					want := fmt.Sprintf("bytes=%d-%d", start, min(size, start+preferredCopyPart)-1)
					if got != want {
						t.Fatalf("range %d = %q, want %q", i, got, want)
					}
				}
			}
		})
	}
}

// TestS3MoveRechecksMetadataBeforeDelete protects replacements that retain the previous ETag.
func TestS3MoveRechecksMetadataBeforeDelete(t *testing.T) {
	original := &s3.HeadObjectOutput{
		ETag: aws.String(`"same"`), VersionId: aws.String("v1"),
		LastModified: aws.Time(time.Unix(100, 0)), Metadata: map[string]string{"owner": "original"},
	}
	for _, test := range []struct {
		name   string
		change func(*s3.HeadObjectOutput)
		err    error
		want   error
	}{
		{name: "user metadata changed", change: func(head *s3.HeadObjectOutput) {
			head.Metadata = map[string]string{"owner": "changed"}
		}, want: storagecore.ErrConflict},
		{name: "version changed", change: func(head *s3.HeadObjectOutput) {
			head.VersionId = aws.String("v2")
		}, want: storagecore.ErrConflict},
		{name: "modification time changed", change: func(head *s3.HeadObjectOutput) {
			head.LastModified = aws.Time(time.Unix(101, 0))
		}, want: storagecore.ErrConflict},
		{name: "could not verify revision", err: errors.New("head failed")},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := &fakeS3{headByKey: map[string]*s3.HeadObjectOutput{"file": original}}
			disk := &driver{client: client, bucket: "bucket"}
			revision, err := disk.CopyMoveFile(context.Background(), "file", "copy")
			if err != nil {
				t.Fatal(err)
			}
			want := test.want
			if test.err != nil {
				delete(client.headByKey, "file")
				client.headErr = test.err
				want = test.err
			} else {
				replacement := *original
				test.change(&replacement)
				client.headByKey["file"] = &replacement
			}
			if err := disk.DeleteMoveFile(t.Context(), "file", revision); !errors.Is(err, want) {
				t.Fatalf("conditional cleanup error = %v, want %v", err, want)
			}
			if len(client.deleteInputs) != 0 {
				t.Fatal("source deletion reached the provider")
			}
		})
	}
}

// TestS3MultipartCopyGuards rejects an unsupported copy before initiating an upload.
func TestS3MultipartCopyGuards(t *testing.T) {
	for _, size := range []int64{maxSingleCopySize + 1, maxSingleCopySize*streamMaxParts + 1} {
		disk := &driver{client: &fakeS3{headByKey: map[string]*s3.HeadObjectOutput{
			"source": {ContentLength: aws.Int64(size), ETag: aws.String(`"observed"`)},
		}}, bucket: "bucket"}
		if err := disk.Copy(t.Context(), "source", "destination"); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("copying %d bytes = %v", size, err)
		}
	}
}

type canceledCopyFixture struct {
	fakeS3
	cancel           context.CancelFunc
	cancelAfterStart bool
	missingTags      bool
	aborted          bool
}

// GetObjectTagging returns one empty tag set or a missing provider response.
func (f *canceledCopyFixture) GetObjectTagging(context.Context, *s3.GetObjectTaggingInput, ...func(*s3.Options)) (*s3.GetObjectTaggingOutput, error) {
	if f.missingTags {
		return nil, nil
	}
	return &s3.GetObjectTaggingOutput{}, nil
}

// CreateMultipartUpload creates the upload before optional cancellation.
func (f *canceledCopyFixture) CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	if f.cancelAfterStart {
		f.cancel()
	}
	return &s3.CreateMultipartUploadOutput{UploadId: aws.String("fixture")}, nil
}

// UploadPartCopy cancels the operation after copying its only part.
func (f *canceledCopyFixture) UploadPartCopy(context.Context, *s3.UploadPartCopyInput, ...func(*s3.Options)) (*s3.UploadPartCopyOutput, error) {
	f.cancel()
	return &s3.UploadPartCopyOutput{CopyPartResult: &types.CopyPartResult{ETag: aws.String("part")}}, nil
}

// CompleteMultipartUpload reports an unexpected attempt to publish after cancellation.
func (f *canceledCopyFixture) CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	return nil, errors.New("canceled copy reached completion")
}

// AbortMultipartUpload records that cleanup received a live context.
func (f *canceledCopyFixture) AbortMultipartUpload(ctx context.Context, _ *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.aborted = ctx.Err() == nil
	return nil, ctx.Err()
}

// TestS3MultipartCopyAbortsOnCancellation covers both sides of the copy loop.
func TestS3MultipartCopyAbortsOnCancellation(t *testing.T) {
	for _, cancelAfterStart := range []bool{true, false} {
		ctx, cancel := context.WithCancel(t.Context())
		client := &canceledCopyFixture{cancel: cancel, cancelAfterStart: cancelAfterStart}
		disk := &driver{client: client, bucket: "bucket"}
		err := disk.copyMultipart(ctx, "source", "destination", &s3.HeadObjectOutput{
			ContentLength: aws.Int64(1), ETag: aws.String("source"),
		})
		cancel()
		if !errors.Is(err, context.Canceled) || !client.aborted {
			t.Fatalf("copy error = %v, aborted = %v", err, client.aborted)
		}
	}
}

// TestS3MultipartCopyRequiresTagResponse stops before initiating an incomplete copy.
func TestS3MultipartCopyRequiresTagResponse(t *testing.T) {
	client := &canceledCopyFixture{missingTags: true}
	disk := &driver{client: client, bucket: "bucket"}
	err := disk.copyMultipart(t.Context(), "source", "destination", &s3.HeadObjectOutput{
		ContentLength: aws.Int64(1), ETag: aws.String("source"),
	})
	if err == nil || client.aborted {
		t.Fatalf("copy error = %v, aborted = %v", err, client.aborted)
	}
}
