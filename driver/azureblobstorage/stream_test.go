package azureblobstorage

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goforj/storage/storagecore"
)

type fullErrorReader struct{ err error }

// Read reports a source failure alongside the final bytes of a block.
func (r fullErrorReader) Read(p []byte) (int, error) {
	return len(p), r.err
}

type stuckUploadReader struct{}

// Read produces no data and never signals EOF.
func (stuckUploadReader) Read([]byte) (int, error) { return 0, nil }

// TestBoundedUploadReader validates the final byte, non-EOF errors, and cancellation.
func TestBoundedUploadReader(t *testing.T) {
	failed := errors.New("source failed")
	for _, tc := range []struct {
		name    string
		reader  io.Reader
		limit   int64
		want    string
		wantErr error
	}{
		{"empty", strings.NewReader(""), 0, "", nil},
		{"exact", strings.NewReader("data"), 4, "data", nil},
		{"shorter", strings.NewReader("data"), 5, "data", nil},
		{"excess", strings.NewReader("extra"), 4, "extr", storagecore.ErrForbidden},
		{"source error at boundary", fullErrorReader{failed}, 4, "", failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &boundedUploadReader{ctx: t.Context(), reader: io.LimitedReader{R: tc.reader, N: tc.limit}}
			got, err := io.ReadAll(reader)
			if string(got) != tc.want || !errors.Is(err, tc.wantErr) {
				t.Fatalf("read = %q, %v", got, err)
			}
		})
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := (&boundedUploadReader{ctx: canceled}).Read(make([]byte, 4)); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}

	exact := &exactReader{ctx: t.Context(), reader: io.LimitedReader{R: fullErrorReader{failed}, N: 4}}
	if n, err := exact.Read(make([]byte, 4)); n != 0 || !errors.Is(err, failed) {
		t.Fatalf("sized reader returned %d bytes with %v", n, err)
	}
}

// TestWriteStreamValidation rejects invalid input before contacting Azure.
func TestWriteStreamValidation(t *testing.T) {
	d := &driver{}
	if err := d.WriteStream(t.Context(), "file", nil); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("nil reader: %v", err)
	}
	if err := d.WriteStream(t.Context(), "", strings.NewReader("file")); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("root path: %v", err)
	}
}

type cancelOnRead struct{ cancel context.CancelFunc }

// Read cancels an active upload as soon as its source is read.
func (r cancelOnRead) Read(p []byte) (int, error) {
	r.cancel()
	return copy(p, "x"), nil
}

// TestBoundedUploadReaderCancellation checks that a concurrent cancel discards newly read bytes.
func TestBoundedUploadReaderCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader := &boundedUploadReader{ctx: ctx, reader: io.LimitedReader{R: cancelOnRead{cancel}, N: 1}}
	if n, err := reader.Read(nil); n != 0 || err != nil {
		t.Fatalf("empty read = %d, %v", n, err)
	}
	if n, err := reader.Read(make([]byte, 1)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read = %d, %v", n, err)
	}
}

// TestWriteStreamStopsReadingAfterStageFailure checks that a final provider error bounds read-ahead.
func TestWriteStreamStopsReadingAfterStageFailure(t *testing.T) {
	var commits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("comp") == "blocklist" {
			commits.Add(1)
		}
		w.Header().Set("x-ms-error-code", "AuthorizationFailure")
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	disk, err := New(ctx, Config{
		Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	reader := &uploadTestReader{remaining: 16 * streamBlockSize}
	if err := disk.(*driver).WriteStream(ctx, "object", reader); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("upload returned %v, want ErrForbidden", err)
	}
	if unread := reader.remaining; unread < 14*streamBlockSize || unread > 15*streamBlockSize {
		t.Fatalf("read %d bytes before returning the provider error", 16*streamBlockSize-unread)
	}
	if commits.Load() != 0 {
		t.Fatal("attempted to commit after staging failed")
	}
}

// TestWriteStreamRetriesStageBlock checks that staging overlaps, retries send the same block, and commit preserves source order.
func TestWriteStreamRetriesStageBlock(t *testing.T) {
	var mu sync.Mutex
	attempts := make(map[string]int)
	var fullID, tailID string
	var committed []string
	var bothStarted = make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("comp") {
		case "block":
			n, err := io.Copy(io.Discard, r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
				return
			}
			id := r.URL.Query().Get("blockid")
			mu.Lock()
			attempts[id]++
			attempt := attempts[id]
			switch n {
			case streamBlockSize:
				fullID = id
			case 1:
				tailID = id
			default:
				t.Errorf("unexpected block size %d", n)
			}
			if len(attempts) == 2 && attempt == 1 {
				close(bothStarted)
			}
			mu.Unlock()
			if n == streamBlockSize && attempt == 1 {
				select {
				case <-bothStarted:
				case <-r.Context().Done():
					return
				}
				w.Header().Set("Retry-After-Ms", "1")
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		case "blocklist":
			var blockList struct {
				Latest []string `xml:"Latest"`
			}
			if err := xml.NewDecoder(r.Body).Decode(&blockList); err != nil {
				t.Errorf("decode block list: %v", err)
			}
			mu.Lock()
			committed = blockList.Latest
			mu.Unlock()
		default:
			t.Errorf("unexpected request: %v", r.URL)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	disk, err := New(ctx, Config{
		Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	reader := &uploadTestReader{remaining: streamBlockSize + 1}
	if err := disk.(*driver).WriteStream(ctx, "object", reader); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fullID == "" || tailID == "" || fullID == tailID || attempts[fullID] != 2 || attempts[tailID] != 1 {
		t.Fatalf("unexpected staging attempts: %v", attempts)
	}
	if len(committed) != 2 || committed[0] != fullID || committed[1] != tailID {
		t.Fatalf("committed block order = %q, want %q then %q", committed, fullID, tailID)
	}
}

// TestWriteStreamSingleRequest covers empty and short streams and rejects source errors before upload.
func TestWriteStreamSingleRequest(t *testing.T) {
	bodies := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Query().Has("comp") {
			t.Errorf("unexpected request %v with read error %v", r.URL, err)
		}
		bodies <- string(body)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	disk, err := New(t.Context(), Config{
		Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	for _, body := range []string{"", "hello"} {
		if err := disk.(*driver).WriteStream(t.Context(), "object", strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
		if uploaded := <-bodies; uploaded != body {
			t.Fatalf("uploaded %q, want %q", uploaded, body)
		}
	}
	failed := errors.New("source failed")
	if err := disk.(*driver).WriteStream(t.Context(), "object", fullErrorReader{failed}); !errors.Is(err, failed) {
		t.Fatalf("upload returned %v, want source failure", err)
	}
	if len(bodies) != 0 {
		t.Fatal("sent a request after a source failure")
	}
}

// TestPutObjectStopsReadingAfterStageFailure checks that a rejected block leaves the rest of a sized stream unread.
func TestPutObjectStopsReadingAfterStageFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("comp") != "block" {
			t.Errorf("unexpected request: %v", r.URL)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	disk, err := New(ctx, Config{
		Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	const size = 8 * streamBlockSize
	reader := &uploadTestReader{remaining: size}
	if _, err := disk.(*driver).PutObject(ctx, "object", reader, storagecore.PutObjectOptions{Size: size}); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("upload returned %v, want ErrForbidden", err)
	}
	if reader.remaining < size-2*streamBlockSize || reader.remaining > size-streamBlockSize {
		t.Fatalf("read %d bytes before returning the provider error", size-reader.remaining)
	}
}

// TestPutObjectRejectsStalledReaders checks the inputs before and at the declared size boundary.
func TestPutObjectRejectsStalledReaders(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upload request: %v", r.URL)
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	disk, err := New(ctx, Config{
		Container: "backups", ConnectionString: "BlobEndpoint=" + server.URL + ";SharedAccessSignature=example",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer disk.Close()
	for _, size := range []int64{0, 1} {
		if _, err := disk.(*driver).PutObject(ctx, "object", stuckUploadReader{}, storagecore.PutObjectOptions{Size: size}); !errors.Is(err, io.ErrNoProgress) {
			t.Errorf("size %d returned %v, want ErrNoProgress", size, err)
		}
	}
}

// TestReadUploadBlockCancellation checks both sides of the source read so canceled uploads stop taking input.
func TestReadUploadBlockCancellation(t *testing.T) {
	t.Run("before reading", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		reader := fullErrorReader{errors.New("source should stay unread")}
		if n, err := readUploadBlock(ctx, reader, make([]byte, 4)); n != 0 || !errors.Is(err, context.Canceled) {
			t.Fatalf("read returned %d bytes and %v, want cancellation before the read", n, err)
		}
	})
	t.Run("while reading", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if n, err := readUploadBlock(ctx, cancelOnRead{cancel}, make([]byte, 4)); n != 1 || !errors.Is(err, context.Canceled) {
			t.Fatalf("read returned %d bytes and %v, want cancellation after the first byte", n, err)
		}
	})
}

// TestBlockBodyDetachesBuffer verifies that a late transport read cannot reach reused memory.
func TestBlockBodyDetachesBuffer(t *testing.T) {
	block := []byte("first")
	body := newBlockBody(block)
	before, err := io.ReadAll(body)
	if err != nil || string(before) != "first" {
		t.Fatalf("read before close = %q, %v", before, err)
	}
	if err := body.Close(); err != nil {
		t.Fatal(err)
	}
	copy(block, "other")
	if _, err := body.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if n, err := body.Read(make([]byte, len(block))); n != 0 || err != io.EOF {
		t.Fatalf("late read = %d bytes, %v", n, err)
	}
}

type uploadTestReader struct{ remaining int }

// Read supplies zero-filled input without allocating the complete stream.
func (r *uploadTestReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), r.remaining)
	clear(p[:n])
	r.remaining -= n
	return n, nil
}
