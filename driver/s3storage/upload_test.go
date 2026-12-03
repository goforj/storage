package s3storage

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/goforj/storage/storagecore"
)

type multipartFixture struct {
	fakeS3
	startErr, partErr, completeErr, abortErr error
	omitID, omitETag                         bool
	partLengths                              []int64
	completed, aborted                       bool
	abortContext                             error
}

// CreateMultipartUpload returns the configured upload ID or initiation error.
func (f *multipartFixture) CreateMultipartUpload(_ context.Context, input *s3.CreateMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	if input.ChecksumAlgorithm != types.ChecksumAlgorithmCrc32 {
		return nil, errors.New("unexpected upload checksum algorithm")
	}
	out := &s3.CreateMultipartUploadOutput{}
	if !f.omitID {
		out.UploadId = aws.String("upload-1")
	}
	return out, f.startErr
}

// UploadPart verifies the part carries exactly the declared number of bytes.
func (f *multipartFixture) UploadPart(_ context.Context, input *s3.UploadPartInput, _ ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	n, err := io.Copy(io.Discard, input.Body)
	f.partLengths = append(f.partLengths, n)
	if input.ChecksumAlgorithm != types.ChecksumAlgorithmCrc32 {
		return nil, errors.New("unexpected part checksum algorithm")
	}
	if err != nil || n != aws.ToInt64(input.ContentLength) {
		return nil, errors.New("incorrect upload part body length")
	}
	out := &s3.UploadPartOutput{ChecksumCRC32: aws.String("part-checksum")}
	if !f.omitETag {
		out.ETag = aws.String("etag")
	}
	return out, f.partErr
}

// CompleteMultipartUpload records the commit attempt and validates part ordering.
func (f *multipartFixture) CompleteMultipartUpload(_ context.Context, input *s3.CompleteMultipartUploadInput, _ ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	f.completed = true
	for i, part := range input.MultipartUpload.Parts {
		if aws.ToInt32(part.PartNumber) != int32(i+1) || aws.ToString(part.ETag) != "etag" || aws.ToString(part.ChecksumCRC32) != "part-checksum" {
			return nil, errors.New("incorrect completed part")
		}
	}
	return nil, f.completeErr
}

// AbortMultipartUpload records whether cleanup retained a usable context.
func (f *multipartFixture) AbortMultipartUpload(ctx context.Context, _ *s3.AbortMultipartUploadInput, _ ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	f.aborted = true
	f.abortContext = ctx.Err()
	return nil, f.abortErr
}

// TestMultipartUploadFailureLifecycle covers source failures and each multipart phase.
func TestMultipartUploadFailureLifecycle(t *testing.T) {
	broken := errors.New("broken")
	for _, tc := range []struct {
		name     string
		fixture  *multipartFixture
		failRead bool
		wantText string
		complete bool
		abort    bool
	}{
		{name: "two parts", fixture: &multipartFixture{}, complete: true},
		{name: "start failure", fixture: &multipartFixture{startErr: broken}, wantText: "broken"},
		{name: "missing ID", fixture: &multipartFixture{omitID: true}, wantText: "upload ID"},
		{name: "part failure", fixture: &multipartFixture{partErr: broken}, wantText: "broken", abort: true},
		{name: "missing ETag", fixture: &multipartFixture{omitETag: true}, wantText: "ETag", abort: true},
		{name: "read failure", fixture: &multipartFixture{}, failRead: true, wantText: "broken", abort: true},
		{name: "completion failure", fixture: &multipartFixture{completeErr: broken}, wantText: "broken", complete: true, abort: true},
		{name: "abort failure", fixture: &multipartFixture{partErr: broken, abortErr: errors.New("cleanup failed")}, wantText: "cleanup failed", abort: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source io.Reader = strings.NewReader("x")
			if tc.failRead {
				source = iotest.ErrReader(broken)
			}
			err := uploadParts(t.Context(), tc.fixture, "bucket", "object", source, []byte("first"))
			if tc.wantText == "" {
				if err != nil || len(tc.fixture.partLengths) != 2 || tc.fixture.partLengths[0] != 5 || tc.fixture.partLengths[1] != 1 {
					t.Fatalf("upload: %v, parts: %v", err, tc.fixture.partLengths)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("upload error = %v, want %q", err, tc.wantText)
			}
			if tc.fixture.completed != tc.complete || tc.fixture.aborted != tc.abort || tc.fixture.abortContext != nil {
				t.Fatalf("complete %t, abort %t, abort context %v", tc.fixture.completed, tc.fixture.aborted, tc.fixture.abortContext)
			}
		})
	}
}

// TestMultipartUploadCancellation verifies that an interrupted source can still abort the upload.
func TestMultipartUploadCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fixture := &multipartFixture{}
	source := cancelUploadReader{reader: strings.NewReader("x"), cancel: cancel}
	err := uploadParts(ctx, fixture, "bucket", "object", objectContextReader{ctx: ctx, reader: &source}, []byte("first"))
	if !errors.Is(err, context.Canceled) || fixture.completed || !fixture.aborted || fixture.abortContext != nil {
		t.Fatalf("upload: %v, completed: %t, aborted: %t, abort context: %v", err, fixture.completed, fixture.aborted, fixture.abortContext)
	}
}

// TestWriteStreamValidation rejects invalid inputs before committing a write.
func TestWriteStreamValidation(t *testing.T) {
	d := &driver{client: &fakeS3{}, bucket: "bucket"}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	for _, tc := range []struct {
		ctx    context.Context
		path   string
		source io.Reader
		want   error
	}{
		{canceled, "file", strings.NewReader("file"), context.Canceled},
		{t.Context(), "file", nil, storagecore.ErrForbidden},
		{t.Context(), "", strings.NewReader("file"), storagecore.ErrForbidden},
		{t.Context(), "file", iotest.ErrReader(io.ErrUnexpectedEOF), io.ErrUnexpectedEOF},
		{t.Context(), "file", io.LimitReader(repeatedByte{}, streamPartSize), storagecore.ErrUnsupported},
	} {
		if err := d.WriteStream(tc.ctx, tc.path, tc.source); !errors.Is(err, tc.want) {
			t.Fatalf("WriteStream(%q) error = %v, want %v", tc.path, err, tc.want)
		}
	}
}

type repeatedByte struct{}

// Read generates data without holding the full file in memory.
func (repeatedByte) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	return len(p), nil
}

type emptyReader struct{}

// Read models a reader that returns no data and never reaches EOF.
func (emptyReader) Read([]byte) (int, error) { return 0, nil }

// TestMultipartBoundaries checks the service part limit and a reader that never progresses.
func TestMultipartBoundaries(t *testing.T) {
	fixture := &multipartFixture{}
	err := uploadParts(t.Context(), fixture, "bucket", "object", repeatedByte{}, []byte("x"))
	if !errors.Is(err, storagecore.ErrForbidden) || len(fixture.partLengths) != streamMaxParts ||
		fixture.completed || !fixture.aborted {
		t.Fatalf("upload: %v, %d parts, completed %t, aborted %t", err, len(fixture.partLengths), fixture.completed, fixture.aborted)
	}
	if _, _, err := readUploadPart(emptyReader{}, make([]byte, 1)); !errors.Is(err, io.ErrNoProgress) {
		t.Fatalf("stalled reader: %v", err)
	}
}

// TestFirstUploadPart checks buffer size, content, and EOF around both size boundaries.
func TestFirstUploadPart(t *testing.T) {
	for _, size := range []int{0, streamProbeSize - 1, streamProbeSize + 1, streamPartSize} {
		src := io.LimitReader(repeatedByte{}, int64(size))
		part, eof, err := firstUploadPart(src)
		wantCapacity := streamProbeSize
		if size >= streamProbeSize {
			wantCapacity = streamPartSize
		}
		if err != nil || len(part) != size || cap(part) != wantCapacity || eof != (size < streamPartSize) {
			t.Fatalf("size %d: part length %d, capacity %d, EOF %t, error %v", size, len(part), cap(part), eof, err)
		}
		if slices.ContainsFunc(part, func(b byte) bool { return b != 'x' }) {
			t.Fatal("first part did not preserve source bytes")
		}
	}
}
