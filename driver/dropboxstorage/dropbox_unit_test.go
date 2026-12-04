package dropboxstorage

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox"
	"github.com/dropbox/dropbox-sdk-go-unofficial/v6/dropbox/files"

	"github.com/goforj/storage/storagecore"
)

// TestDropboxConstructors verifies token, prefix, context, and registry validation.
func TestDropboxConstructors(t *testing.T) {
	if got := (Config{}).DriverName(); got != "dropbox" {
		t.Fatalf("DriverName = %q", got)
	}

	t.Run("new missing token", func(t *testing.T) {
		_, err := New(context.Background(), Config{})
		if err == nil {
			t.Fatal("New returned nil error")
		}
	})

	t.Run("new success", func(t *testing.T) {
		got, err := New(context.Background(), Config{Token: "token", Prefix: "pre"})
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		if got == nil {
			t.Fatal("New returned nil storage")
		}
		if err := got.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
	})

	t.Run("invalid prefix", func(t *testing.T) {
		if _, err := New(context.Background(), Config{Token: "token", Prefix: "../bad"}); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("New invalid prefix error = %v", err)
		}
	})

	t.Run("canceled setup", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := newFromDiskConfig(ctx, Config{Token: "token"}.ResolvedConfig()); !errors.Is(err, context.Canceled) {
			t.Fatalf("setup canceled error = %v", err)
		}
	})
}

type errNotFound struct{}

// Error mimics Dropbox's legacy not-found summary for compatibility tests.
func (errNotFound) Error() string { return "not_found/.." }

// TestDropboxPrefixHelpers verifies API-root encoding and exact logical prefix stripping.
func TestDropboxPrefixHelpers(t *testing.T) {
	d := &driver{prefix: "pre"}
	fp, err := d.fullPath("file.txt")
	if err != nil {
		t.Fatalf("fullPath err: %v", err)
	}
	if fp != "/pre/file.txt" {
		t.Fatalf("unexpected fullPath %q", fp)
	}
	if got := d.stripPrefix("/pre/path/to"); got != "path/to" {
		t.Fatalf("stripPrefix got %q", got)
	}
	if got := (&driver{}).stripPrefix("/path/to"); got != "path/to" {
		t.Fatalf("stripPrefix without prefix got %q", got)
	}
	root, err := (&driver{}).fullPath("")
	if err != nil {
		t.Fatalf("root fullPath err: %v", err)
	}
	if root != "" {
		t.Fatalf("root fullPath = %q, want empty Dropbox root", root)
	}
}

// TestDropboxWrapError verifies Dropbox absence summaries retain ErrNotFound identity.
func TestDropboxWrapError(t *testing.T) {
	if err := wrapError(errNotFound{}); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected ErrNotFound")
	}
	if err := wrapError(errors.New("other")); errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("unexpected ErrNotFound")
	}
}

type fakeDropbox struct {
	getData       string
	getReader     io.ReadCloser
	getErr        error
	downloadHook  func()
	putErr        error
	uploadHook    func()
	createErr     error
	delErr        error
	deleteHook    func(*files.DeleteArg) error
	createHook    func()
	moveHook      func()
	metaHook      func()
	listHook      func()
	continueHook  func()
	linkHook      func()
	moveErr       error
	metaErr       error
	metaOut       files.IsMetadata
	listErr       error
	listOut       *files.ListFolderResult
	linkErr       error
	linkURL       string
	continueOut   *files.ListFolderResult
	continueErr   error
	continueSeq   []*files.ListFolderResult
	continueArgs  []*files.ListFolderContinueArg
	uploaded      []byte
	downloadArgs  []*files.DownloadArg
	uploadArgs    []*files.UploadArg
	deleteArgs    []*files.DeleteArg
	createArgs    []*files.CreateFolderArg
	moveArgs      []*files.RelocationArg
	listArgs      []*files.ListFolderArg
	metadataArgs  []*files.GetMetadataArg
	metaByPath    map[string]files.IsMetadata
	metaErrByPath map[string]error
	metaSeq       []files.IsMetadata
	metaErrSeq    []error
}

// DownloadContext records its argument and returns the configured body, payload, or failure.
func (f *fakeDropbox) DownloadContext(_ context.Context, arg *files.DownloadArg) (*files.FileMetadata, io.ReadCloser, error) {
	f.downloadArgs = append(f.downloadArgs, arg)
	if f.downloadHook != nil {
		f.downloadHook()
	}
	if f.getErr != nil {
		if f.getReader != nil {
			return nil, f.getReader, f.getErr
		}
		return nil, nil, f.getErr
	}
	if f.getReader != nil {
		return &files.FileMetadata{}, f.getReader, nil
	}
	return &files.FileMetadata{}, io.NopCloser(strings.NewReader(f.getData)), nil
}

// UploadContext captures request metadata and bytes before running any completion hook.
func (f *fakeDropbox) UploadContext(_ context.Context, arg *files.UploadArg, content io.Reader) (*files.FileMetadata, error) {
	f.uploadArgs = append(f.uploadArgs, arg)
	if f.putErr != nil {
		return nil, f.putErr
	}
	data, err := io.ReadAll(content)
	if err != nil {
		return nil, err
	}
	f.uploaded = data
	if f.uploadHook != nil {
		f.uploadHook()
	}
	return &files.FileMetadata{}, nil
}

// DeleteV2Context records deletion requests and delegates path-sensitive fixture behavior.
func (f *fakeDropbox) DeleteV2Context(_ context.Context, arg *files.DeleteArg) (*files.DeleteResult, error) {
	f.deleteArgs = append(f.deleteArgs, arg)
	if f.deleteHook != nil {
		return nil, f.deleteHook(arg)
	}
	return nil, f.delErr
}

// CreateFolderV2Context records folder creation and updates fixture metadata on success.
func (f *fakeDropbox) CreateFolderV2Context(_ context.Context, arg *files.CreateFolderArg) (*files.CreateFolderResult, error) {
	f.createArgs = append(f.createArgs, arg)
	if f.createHook != nil {
		f.createHook()
	}
	if f.createErr != nil {
		return nil, f.createErr
	}
	if f.metaByPath != nil {
		f.metaByPath[arg.Path] = &files.FolderMetadata{Metadata: files.Metadata{PathLower: arg.Path}}
	}
	return &files.CreateFolderResult{}, nil
}

// MoveV2Context records relocation arguments and returns the configured failure.
func (f *fakeDropbox) MoveV2Context(_ context.Context, arg *files.RelocationArg) (*files.RelocationResult, error) {
	f.moveArgs = append(f.moveArgs, arg)
	if f.moveHook != nil {
		f.moveHook()
	}
	if f.moveErr != nil {
		return nil, f.moveErr
	}
	return &files.RelocationResult{}, nil
}

// GetMetadataContext resolves path-specific fixture metadata and failures before shared defaults.
func (f *fakeDropbox) GetMetadataContext(_ context.Context, arg *files.GetMetadataArg) (files.IsMetadata, error) {
	f.metadataArgs = append(f.metadataArgs, arg)
	if f.metaHook != nil {
		f.metaHook()
	}
	if len(f.metaSeq) > 0 || len(f.metaErrSeq) > 0 {
		var metadata files.IsMetadata
		var err error
		if len(f.metaSeq) > 0 {
			metadata = f.metaSeq[0]
			f.metaSeq = f.metaSeq[1:]
		}
		if len(f.metaErrSeq) > 0 {
			err = f.metaErrSeq[0]
			f.metaErrSeq = f.metaErrSeq[1:]
		}
		return metadata, err
	}
	if err, ok := f.metaErrByPath[arg.Path]; ok {
		return nil, err
	}
	if f.metaByPath != nil {
		if metadata, ok := f.metaByPath[arg.Path]; ok {
			return metadata, nil
		}
		return nil, errNotFound{}
	}
	if f.metaErr != nil {
		return nil, f.metaErr
	}
	return f.metaOut, nil
}

// ListFolderContext records the initial query and returns its configured page.
func (f *fakeDropbox) ListFolderContext(_ context.Context, arg *files.ListFolderArg) (*files.ListFolderResult, error) {
	f.listArgs = append(f.listArgs, arg)
	if f.listHook != nil {
		f.listHook()
	}
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.listOut != nil {
		return f.listOut, nil
	}
	return &files.ListFolderResult{}, nil
}

// ListFolderContinueContext records cursors and consumes configured pages iteratively.
func (f *fakeDropbox) ListFolderContinueContext(_ context.Context, arg *files.ListFolderContinueArg) (*files.ListFolderResult, error) {
	f.continueArgs = append(f.continueArgs, arg)
	if f.continueHook != nil {
		f.continueHook()
	}
	if f.continueErr != nil {
		return nil, f.continueErr
	}
	if len(f.continueSeq) > 0 {
		out := f.continueSeq[0]
		f.continueSeq = f.continueSeq[1:]
		return out, nil
	}
	if f.continueOut != nil {
		return f.continueOut, nil
	}
	return &files.ListFolderResult{}, nil
}

// GetTemporaryLinkContext returns the configured public link or signing failure.
func (f *fakeDropbox) GetTemporaryLinkContext(_ context.Context, arg *files.GetTemporaryLinkArg) (*files.GetTemporaryLinkResult, error) {
	if f.linkHook != nil {
		f.linkHook()
	}
	if f.linkErr != nil {
		return nil, f.linkErr
	}
	return &files.GetTemporaryLinkResult{Link: f.linkURL}, nil
}

// TestDropboxStorageOperations verifies core object and listing behavior through the SDK boundary.
func TestDropboxStorageOperations(t *testing.T) {
	client := &fakeDropbox{
		getData: "hello",
		metaByPath: map[string]files.IsMetadata{
			"/pre":          &files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre"}},
			"/pre/file.txt": &files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/file.txt"}, Size: 5},
		},
		listOut: &files.ListFolderResult{
			Entries: []files.IsMetadata{
				&files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/file.txt"}, Size: 3},
				&files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre/dir"}},
			},
		},
	}
	d := &driver{client: client, prefix: "pre"}

	if _, err := d.Get(context.Background(), "file.txt"); err != nil {
		t.Fatalf("Get err: %v", err)
	}
	if err := d.Put(context.Background(), "file.txt", []byte("abc")); err != nil {
		t.Fatalf("Put err: %v", err)
	}
	if string(client.uploaded) != "abc" {
		t.Fatalf("uploaded = %q", client.uploaded)
	}
	exists, err := d.Exists(context.Background(), "file.txt")
	if err != nil || !exists {
		t.Fatalf("Exists err %v exists %v", err, exists)
	}
	entry, err := d.Stat(context.Background(), "file.txt")
	if err != nil {
		t.Fatalf("Stat err: %v", err)
	}
	if entry.Path != "file.txt" || entry.Size != 5 || entry.IsDir {
		t.Fatalf("Stat entry = %+v", entry)
	}
	entries, err := d.List(context.Background(), "")
	if err != nil || len(entries) != 2 {
		t.Fatalf("List err %v entries %v", err, entries)
	}
	if entries[0].Path != "dir" || entries[1].Path != "file.txt" {
		t.Fatalf("List order = %+v", entries)
	}
	if _, err := d.URL(context.Background(), "file.txt"); err != nil {
		t.Fatalf("URL err: %v", err)
	}

	client.delErr = errNotFound{}
	if err := d.Delete(context.Background(), "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("expected wrapped not found, got %v", err)
	}
}

// TestDropboxWalk verifies recursive metadata becomes deterministic logical entries.
func TestDropboxWalk(t *testing.T) {
	client := &fakeDropbox{
		listOut: &files.ListFolderResult{
			Entries: []files.IsMetadata{
				&files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/file.txt"}, Size: 3},
			},
			HasMore: true,
			Cursor:  "cursor",
		},
		continueOut: &files.ListFolderResult{
			Entries: []files.IsMetadata{
				&files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre/dir"}},
			},
		},
	}
	d := &driver{client: client, prefix: "pre"}

	var got []storagecore.Entry
	if err := d.Walk(context.Background(), "", func(entry storagecore.Entry) error {
		got = append(got, entry)
		return nil
	}); err != nil {
		t.Fatalf("Walk: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("Walk entries = %v", got)
	}
	if got[0].Path != "dir" || got[1].Path != "file.txt" {
		t.Fatalf("Walk order = %+v", got)
	}

	want := errors.New("stop")
	if err := d.Walk(context.Background(), "", func(storagecore.Entry) error { return want }); !errors.Is(err, want) {
		t.Fatalf("Walk callback error = %v", err)
	}
}

// TestDropboxListContinue verifies continuation pages append without losing cursor state.
func TestDropboxListContinue(t *testing.T) {
	client := &fakeDropbox{
		continueOut: &files.ListFolderResult{
			Entries: []files.IsMetadata{
				&files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/file2.txt"}, Size: 4},
			},
		},
	}
	d := &driver{client: client, prefix: "pre"}

	var entries []storagecore.Entry
	if err := d.listContinue(context.Background(), files.NewListFolderContinueArg("cursor"), &entries); err != nil {
		t.Fatalf("listContinue: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "file2.txt" {
		t.Fatalf("listContinue entries = %+v", entries)
	}
}

// TestDropboxWrappersAndErrors verifies API adapters and portable error classifications.
func TestDropboxWrappersAndErrors(t *testing.T) {
	client := &fakeDropbox{
		getErr:  errors.New("boom"),
		putErr:  errors.New("boom"),
		delErr:  errors.New("boom"),
		metaErr: errors.New("boom"),
		linkErr: errors.New("boom"),
	}
	d := &driver{client: client, prefix: "pre"}

	if err := d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); err != nil {
		t.Fatalf("Walk wrapper: %v", err)
	}

	if _, err := d.Get(context.Background(), "../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Get invalid path error = %v", err)
	}
	if err := d.Put(context.Background(), "file.txt", []byte("x")); err == nil {
		t.Fatal("Put returned nil error")
	}
	if err := d.Delete(context.Background(), "file.txt"); err == nil {
		t.Fatal("Delete returned nil error")
	}
	if _, err := d.Exists(context.Background(), "file.txt"); err == nil {
		t.Fatal("Exists returned nil error")
	}
	if _, err := d.URL(context.Background(), "file.txt"); err == nil {
		t.Fatal("URL returned nil error")
	}
	if _, err := d.Exists(context.Background(), "../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Exists invalid path error = %v", err)
	}
	if _, err := d.List(context.Background(), "../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("List invalid path error = %v", err)
	}
	if err := d.Walk(context.Background(), "../bad", func(storagecore.Entry) error { return nil }); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Walk invalid path error = %v", err)
	}
}

// TestDropboxStatBranches verifies file, folder, missing, and malformed metadata handling.
func TestDropboxStatBranches(t *testing.T) {
	t.Run("folder metadata", func(t *testing.T) {
		d := &driver{
			client: &fakeDropbox{
				metaOut: &files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre/folder"}},
			},
			prefix: "pre",
		}
		entry, err := d.Stat(context.Background(), "folder")
		if err != nil {
			t.Fatalf("Stat: %v", err)
		}
		if !entry.IsDir || entry.Path != "folder" {
			t.Fatalf("folder entry = %+v", entry)
		}
		exists, err := d.Exists(context.Background(), "folder")
		if err != nil || exists {
			t.Fatalf("Exists folder = %v, %v", exists, err)
		}
	})

	t.Run("unsupported metadata", func(t *testing.T) {
		d := &driver{
			client: &fakeDropbox{
				metaOut: &files.DeletedMetadata{Metadata: files.Metadata{PathLower: "/pre/deleted"}},
			},
			prefix: "pre",
		}
		if _, err := d.Stat(context.Background(), "deleted"); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("Stat unsupported error = %v", err)
		}
	})

	t.Run("canceled context", func(t *testing.T) {
		d := &driver{client: &fakeDropbox{}, prefix: "pre"}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := d.Stat(ctx, "file.txt"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Stat canceled error = %v", err)
		}
	})
}

// TestDropboxCopyAndMove verifies copy payloads and Dropbox relocation requests.
func TestDropboxCopyAndMove(t *testing.T) {
	client := &fakeDropbox{
		getData: "payload",
		metaByPath: map[string]files.IsMetadata{
			"/pre":         &files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre"}},
			"/pre/src.txt": &files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/src.txt"}},
		},
	}
	d := &driver{client: client, prefix: "pre"}

	if err := d.Copy(context.Background(), "src.txt", "dst.txt"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	if string(client.uploaded) != "payload" {
		t.Fatalf("copied upload = %q", client.uploaded)
	}

	if err := d.Move(context.Background(), "src.txt", "moved.txt"); err != nil {
		t.Fatalf("Move: %v", err)
	}

	client.moveErr = errors.New("move boom")
	if err := d.Move(context.Background(), "src.txt", "broken.txt"); err == nil {
		t.Fatal("Move returned nil error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := d.Copy(ctx, "src.txt", "dst.txt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Copy canceled error = %v", err)
	}
}

// TestDropboxListAndWalkErrors verifies listing, continuation, callbacks, and traversal failures propagate.
func TestDropboxListAndWalkErrors(t *testing.T) {
	client := &fakeDropbox{listErr: errors.New("boom")}
	d := &driver{client: client, prefix: "pre"}
	if _, err := d.List(context.Background(), "folder"); err == nil {
		t.Fatal("List returned nil error")
	}
	if err := d.walkPage(context.Background(), files.NewListFolderArg("/pre"), func(storagecore.Entry) error { return nil }); err == nil {
		t.Fatal("walkPage returned nil error")
	}

	client = &fakeDropbox{continueOut: nil, listOut: &files.ListFolderResult{HasMore: true, Cursor: "cursor"}}
	d = &driver{client: client, prefix: "pre"}
	if err := d.Walk(context.Background(), "", func(storagecore.Entry) error { return nil }); err != nil {
		t.Fatalf("Walk empty continue: %v", err)
	}

	client = &fakeDropbox{}
	d = &driver{client: client, prefix: "pre"}
	var entries []storagecore.Entry
	if err := d.listContinue(context.Background(), files.NewListFolderContinueArg("cursor"), &entries); err != nil {
		t.Fatalf("listContinue empty: %v", err)
	}

	client = &fakeDropbox{
		continueSeq: []*files.ListFolderResult{
			{
				Entries: []files.IsMetadata{
					&files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/file3.txt"}, Size: 5},
				},
				HasMore: true,
				Cursor:  "next",
			},
			{
				Entries: []files.IsMetadata{
					&files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre/folder"}},
				},
			},
		},
	}
	d = &driver{client: client, prefix: "pre"}
	entries = nil
	if err := d.listContinue(context.Background(), files.NewListFolderContinueArg("cursor"), &entries); err != nil {
		t.Fatalf("listContinue recursive: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("listContinue recursive entries = %+v", entries)
	}
}

// TestDropboxGetContextReadFailure verifies failed downloads still close their response body.
func TestDropboxGetContextReadFailure(t *testing.T) {
	body := &trackedReadCloser{reader: errReader{}}
	client := &fakeDropbox{
		getReader: body,
	}
	d := &driver{client: client, prefix: "pre"}
	if _, err := d.Get(context.Background(), "file.txt"); err == nil {
		t.Fatal("Get returned nil error")
	}
	if !body.closed {
		t.Fatal("Get did not close failed download body")
	}
}

// TestDropboxExistsFalseOnNotFound verifies missing metadata produces false without an error.
func TestDropboxExistsFalseOnNotFound(t *testing.T) {
	d := &driver{client: &fakeDropbox{metaErr: errNotFound{}}, prefix: "pre"}
	ok, err := d.Exists(context.Background(), "missing.txt")
	if err != nil || ok {
		t.Fatalf("Exists missing = %v err=%v", ok, err)
	}
}

type errReader struct{}

// Read injects a deterministic failure after a download opens.
func (errReader) Read([]byte) (int, error) { return 0, errors.New("read boom") }

// trackedReadCloser records cleanup and can inject a close failure.
type trackedReadCloser struct {
	reader   io.Reader
	closeErr error
	closed   bool
}

// Read delegates stream reads to the configured reader.
func (r *trackedReadCloser) Read(p []byte) (int, error) {
	return r.reader.Read(p)
}

// Close records cleanup before returning the configured failure.
func (r *trackedReadCloser) Close() error {
	r.closed = true
	return r.closeErr
}

// TestDropboxGetContextClosesDownload verifies response cleanup errors remain observable.
func TestDropboxGetContextClosesDownload(t *testing.T) {
	closeErr := errors.New("close failed")
	body := &trackedReadCloser{reader: strings.NewReader("contents"), closeErr: closeErr}
	d := &driver{client: &fakeDropbox{getReader: body}}
	if _, err := d.Get(context.Background(), "file.txt"); !errors.Is(err, closeErr) {
		t.Fatalf("Get close error = %v", err)
	}
	if !body.closed {
		t.Fatal("Get did not close download body")
	}
}

// TestDropboxGetContextClosesBodyAfterSDKCancellation verifies post-call cancellation cannot leak a response.
func TestDropboxGetContextClosesBodyAfterSDKCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	closeErr := errors.New("close failed")
	body := &trackedReadCloser{reader: strings.NewReader("contents"), closeErr: closeErr}
	d := &driver{client: &fakeDropbox{getReader: body, downloadHook: cancel}}
	_, err := d.Get(ctx, "file.txt")
	if !errors.Is(err, context.Canceled) || !errors.Is(err, closeErr) {
		t.Fatalf("Get error = %v", err)
	}
	if !body.closed {
		t.Fatal("Get did not close the canceled response body")
	}
}

// TestDropboxPutOverwritesAndCreatesParents verifies parent creation and overwrite upload mode.
func TestDropboxPutOverwritesAndCreatesParents(t *testing.T) {
	client := &fakeDropbox{metaByPath: make(map[string]files.IsMetadata)}
	d := &driver{client: client, prefix: "pre"}

	if err := d.Put(context.Background(), "one/two/file.txt", []byte("contents")); err != nil {
		t.Fatalf("Put: %v", err)
	}
	wantCreated := []string{"/pre", "/pre/one", "/pre/one/two"}
	if len(client.createArgs) != len(wantCreated) {
		t.Fatalf("created paths = %v", createPaths(client.createArgs))
	}
	for i, want := range wantCreated {
		if client.createArgs[i].Path != want {
			t.Fatalf("created path %d = %q, want %q", i, client.createArgs[i].Path, want)
		}
	}
	if len(client.uploadArgs) != 1 {
		t.Fatalf("upload calls = %d", len(client.uploadArgs))
	}
	if client.uploadArgs[0].Path != "/pre/one/two/file.txt" {
		t.Fatalf("upload path = %q", client.uploadArgs[0].Path)
	}
	if client.uploadArgs[0].Mode == nil || client.uploadArgs[0].Mode.Tag != files.WriteModeOverwrite {
		t.Fatalf("upload mode = %+v, want overwrite", client.uploadArgs[0].Mode)
	}
}

// TestDropboxPutRechecksContextAfterSDKSuccess verifies post-upload cancellation remains observable.
func TestDropboxPutRechecksContextAfterSDKSuccess(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	client := &fakeDropbox{
		metaByPath: map[string]files.IsMetadata{
			"/pre": &files.FolderMetadata{Metadata: files.Metadata{PathLower: "/pre"}},
		},
		uploadHook: cancel,
	}
	d := &driver{client: client, prefix: "pre"}
	if err := d.Put(ctx, "file.txt", []byte("contents")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Put post-upload cancellation error = %v", err)
	}
}

// TestDropboxMakeDirAndMoveCreateParents verifies nested operations create missing destination folders.
func TestDropboxMakeDirAndMoveCreateParents(t *testing.T) {
	client := &fakeDropbox{metaByPath: make(map[string]files.IsMetadata)}
	d := &driver{client: client, prefix: "pre"}

	if err := d.MakeDir(context.Background(), "one/two"); err != nil {
		t.Fatalf("MakeDir: %v", err)
	}
	if got := createPaths(client.createArgs); strings.Join(got, ",") != "/pre,/pre/one,/pre/one/two" {
		t.Fatalf("MakeDir created = %v", got)
	}

	client.createArgs = nil
	client.metaByPath["/pre/source.txt"] = &files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/source.txt"}}
	if err := d.Move(context.Background(), "source.txt", "three/four/destination.txt"); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if got := createPaths(client.createArgs); strings.Join(got, ",") != "/pre/three,/pre/three/four" {
		t.Fatalf("Move created = %v", got)
	}
	if len(client.moveArgs) != 1 || client.moveArgs[0].FromPath != "/pre/source.txt" || client.moveArgs[0].ToPath != "/pre/three/four/destination.txt" {
		t.Fatalf("MoveV2 args = %+v", client.moveArgs)
	}
}

// TestDropboxDeleteRejectsRootAndDirectories verifies deletion is file-only and never targets the logical root.
func TestDropboxDeleteRejectsRootAndDirectories(t *testing.T) {
	for _, prefix := range []string{"", "pre"} {
		t.Run("root prefix "+prefix, func(t *testing.T) {
			client := &fakeDropbox{}
			d := &driver{client: client, prefix: prefix}
			if err := d.Delete(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Delete root error = %v", err)
			}
			if len(client.deleteArgs) != 0 || len(client.metadataArgs) != 0 {
				t.Fatalf("Dropbox API called for root delete: metadata=%d delete=%d", len(client.metadataArgs), len(client.deleteArgs))
			}
		})
	}

	for _, name := range []string{"empty", "nonempty"} {
		t.Run(name+" directory", func(t *testing.T) {
			client := &fakeDropbox{metaByPath: map[string]files.IsMetadata{
				"/folder": &files.FolderMetadata{Metadata: files.Metadata{PathLower: "/folder"}},
			}}
			d := &driver{client: client}
			if err := d.Delete(context.Background(), "folder"); !errors.Is(err, storagecore.ErrUnsupported) {
				t.Fatalf("Delete directory error = %v", err)
			}
			if len(client.deleteArgs) != 0 || len(client.listArgs) != 0 {
				t.Fatalf("recursive delete path reached: list=%d delete=%d", len(client.listArgs), len(client.deleteArgs))
			}
		})
	}
}

// TestDropboxDeleteUsesRevisionGuard verifies a path replacement cannot turn file deletion into recursive folder deletion.
func TestDropboxDeleteUsesRevisionGuard(t *testing.T) {
	conflict := files.DeleteV2APIError{
		EndpointError: &files.DeleteError{
			Tagged:    dropbox.Tagged{Tag: files.DeleteErrorPathWrite},
			PathWrite: &files.WriteError{Tagged: dropbox.Tagged{Tag: files.WriteErrorConflict}},
		},
	}
	client := &fakeDropbox{
		metaOut: &files.FileMetadata{Metadata: files.Metadata{PathLower: "/file.txt"}, Rev: "rev-1"},
		deleteHook: func(arg *files.DeleteArg) error {
			if arg.ParentRev != "rev-1" {
				t.Fatalf("DeleteV2 ParentRev = %q", arg.ParentRev)
			}
			// This conflict models the file becoming a folder after metadata lookup.
			return conflict
		},
	}
	d := &driver{client: client}
	if err := d.Delete(context.Background(), "file.txt"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Delete replacement conflict error = %v", err)
	}
	if len(client.metadataArgs) != 1 || len(client.deleteArgs) != 1 {
		t.Fatalf("delete calls: metadata=%d delete=%d", len(client.metadataArgs), len(client.deleteArgs))
	}
}

// TestDropboxMoveValidatesSourceBeforeCreatingParents verifies absent sources cause no destination mutations.
func TestDropboxMoveValidatesSourceBeforeCreatingParents(t *testing.T) {
	client := &fakeDropbox{metaByPath: make(map[string]files.IsMetadata)}
	d := &driver{client: client}
	if err := d.Move(context.Background(), "missing.txt", "new/parent/file.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Move missing source error = %v", err)
	}
	if len(client.createArgs) != 0 || len(client.moveArgs) != 0 {
		t.Fatalf("Move mutated destination for missing source: create=%d move=%d", len(client.createArgs), len(client.moveArgs))
	}

	client.metaByPath["/folder"] = &files.FolderMetadata{Metadata: files.Metadata{PathLower: "/folder"}}
	if err := d.Move(context.Background(), "folder", "folder/child/destination"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Move nested destination error = %v", err)
	}
	if len(client.createArgs) != 0 || len(client.moveArgs) != 0 {
		t.Fatalf("Move mutated nested destination: create=%d move=%d", len(client.createArgs), len(client.moveArgs))
	}
}

// TestDropboxMoveRejectsCaseInsensitiveDescendants verifies Dropbox's case-folded namespace cannot move into itself.
func TestDropboxMoveRejectsCaseInsensitiveDescendants(t *testing.T) {
	client := &fakeDropbox{metaByPath: map[string]files.IsMetadata{
		"/Foo": &files.FolderMetadata{Metadata: files.Metadata{PathDisplay: "/Foo"}},
	}}
	d := &driver{client: client}
	if err := d.Move(context.Background(), "Foo", "foo/child"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("Move folded descendant error = %v", err)
	}
	if len(client.createArgs) != 0 || len(client.moveArgs) != 0 {
		t.Fatal("Move mutated Dropbox for a folded descendant")
	}

	client.metaByPath["/foo"] = client.metaByPath["/Foo"]
	if err := d.Move(context.Background(), "Foo", "foo"); err != nil {
		t.Fatalf("Move case-only rename: %v", err)
	}
	if len(client.moveArgs) != 1 || client.moveArgs[0].FromPath != "/Foo" || client.moveArgs[0].ToPath != "/foo" {
		t.Fatalf("case-only MoveV2 args = %+v", client.moveArgs)
	}
}

// TestDropboxUsesEmptyAPIPathForRoot verifies Dropbox API calls encode the backend root as an empty path.
func TestDropboxUsesEmptyAPIPathForRoot(t *testing.T) {
	client := &fakeDropbox{}
	d := &driver{client: client}
	if _, err := d.List(context.Background(), ""); err != nil {
		t.Fatalf("List root: %v", err)
	}
	if len(client.listArgs) != 1 || client.listArgs[0].Path != "" {
		t.Fatalf("ListFolder root args = %+v", client.listArgs)
	}
}

// TestDropboxMissingPrefixedRootIsEmpty verifies an absent configured prefix behaves as an empty namespace.
func TestDropboxMissingPrefixedRootIsEmpty(t *testing.T) {
	client := &fakeDropbox{listErr: errNotFound{}}
	d := &driver{client: client, prefix: "pre"}
	entries, err := d.List(context.Background(), "")
	if err != nil || len(entries) != 0 {
		t.Fatalf("List missing root = %+v, %v", entries, err)
	}
	called := false
	if err := d.Walk(context.Background(), "", func(storagecore.Entry) error {
		called = true
		return nil
	}); err != nil {
		t.Fatalf("Walk missing root: %v", err)
	}
	if called {
		t.Fatal("Walk called callback for missing logical root")
	}
}

// TestDropboxLogicalRootGuards verifies synthetic-root reads and mutations cannot alias a backend object.
func TestDropboxLogicalRootGuards(t *testing.T) {
	for _, prefix := range []string{"", "pre"} {
		t.Run("prefix "+prefix, func(t *testing.T) {
			client := &fakeDropbox{metaByPath: make(map[string]files.IsMetadata)}
			d := &driver{client: client, prefix: prefix}
			if err := d.Put(context.Background(), "", []byte("x")); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Put root error = %v", err)
			}
			if err := d.MakeDir(context.Background(), ""); err != nil {
				t.Fatalf("MakeDir root: %v", err)
			}
			if err := d.Copy(context.Background(), "", "copy.txt"); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Copy source root error = %v", err)
			}
			if err := d.Copy(context.Background(), "source.txt", ""); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Copy destination root error = %v", err)
			}
			if err := d.Move(context.Background(), "source.txt", ""); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Move destination root error = %v", err)
			}
			if err := d.Move(context.Background(), "", "destination.txt"); !errors.Is(err, storagecore.ErrForbidden) {
				t.Fatalf("Move source root error = %v", err)
			}
			entry, err := d.Stat(context.Background(), "")
			if err != nil || !entry.IsDir || entry.Path != "" {
				t.Fatalf("Stat root = %+v, %v", entry, err)
			}
			if len(client.uploadArgs) != 0 || len(client.moveArgs) != 0 || len(client.createArgs) != 0 {
				t.Fatalf("mutating API called for logical root: upload=%d move=%d create=%d", len(client.uploadArgs), len(client.moveArgs), len(client.createArgs))
			}
		})
	}
}

// TestDropboxCopyAndMoveSamePathAreNoOps verifies normalized no-ops validate sources without mutation.
func TestDropboxCopyAndMoveSamePathAreNoOps(t *testing.T) {
	for _, prefix := range []string{"", "pre"} {
		t.Run("prefix "+prefix, func(t *testing.T) {
			full := "/File.txt"
			if prefix != "" {
				full = "/" + prefix + "/File.txt"
			}
			client := &fakeDropbox{
				getData: "contents",
				metaByPath: map[string]files.IsMetadata{
					full: &files.FileMetadata{Metadata: files.Metadata{PathDisplay: full}},
				},
			}
			d := &driver{client: client, prefix: prefix}
			if err := d.Copy(context.Background(), "folder/../File.txt", "File.txt"); err != nil {
				t.Fatalf("Copy same path: %v", err)
			}
			if err := d.Move(context.Background(), "File.txt", "File.txt"); err != nil {
				t.Fatalf("Move same path: %v", err)
			}
			if len(client.downloadArgs) != 1 || len(client.metadataArgs) != 1 {
				t.Fatalf("source validation calls: download=%d metadata=%d", len(client.downloadArgs), len(client.metadataArgs))
			}
			if len(client.uploadArgs)+len(client.moveArgs)+len(client.createArgs) != 0 {
				t.Fatal("Dropbox mutation API called for same-path operation")
			}
		})
	}

	missing := &driver{client: &fakeDropbox{getErr: errNotFound{}}}
	if err := missing.Copy(context.Background(), "missing.txt", "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Copy missing same path error = %v", err)
	}
	missing.client = &fakeDropbox{metaErr: errNotFound{}}
	if err := missing.Move(context.Background(), "missing.txt", "missing.txt"); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("Move missing same path error = %v", err)
	}
}

// TestDropboxPreservesDisplayPathCasing verifies logical results retain Dropbox display casing.
func TestDropboxPreservesDisplayPathCasing(t *testing.T) {
	metadata := files.Metadata{PathLower: "/root/mixed.txt", PathDisplay: "/RoOt/MiXeD.txt"}
	client := &fakeDropbox{
		metaByPath: map[string]files.IsMetadata{
			"/root/mixed.txt": &files.FileMetadata{Metadata: metadata, Size: 7},
		},
		listOut: &files.ListFolderResult{Entries: []files.IsMetadata{
			&files.FileMetadata{Metadata: metadata, Size: 7},
		}},
	}
	d := &driver{client: client, prefix: "root"}
	entry, err := d.Stat(context.Background(), "mixed.txt")
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if entry.Path != "MiXeD.txt" {
		t.Fatalf("Stat path = %q", entry.Path)
	}
	entries, err := d.List(context.Background(), "")
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(entries) != 1 || entries[0].Path != "MiXeD.txt" {
		t.Fatalf("List entries = %+v", entries)
	}
}

// TestDropboxTypedErrors verifies structured lookup and authorization failures map portably.
func TestDropboxTypedErrors(t *testing.T) {
	notFound := files.GetMetadataAPIError{
		APIError: dropbox.APIError{ErrorSummary: "path/not_found"},
		EndpointError: &files.GetMetadataError{
			Tagged: dropbox.Tagged{Tag: files.GetMetadataErrorPath},
			Path:   &files.LookupError{Tagged: dropbox.Tagged{Tag: files.LookupErrorNotFound}},
		},
	}
	if err := wrapError(notFound); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("typed not-found error = %v", err)
	}

	forbidden := files.UploadAPIError{
		APIError: dropbox.APIError{ErrorSummary: "path/no_write_permission"},
		EndpointError: &files.UploadError{
			Tagged: dropbox.Tagged{Tag: files.UploadErrorPath},
			Path: &files.UploadWriteFailed{
				Reason: &files.WriteError{Tagged: dropbox.Tagged{Tag: files.WriteErrorNoWritePermission}},
			},
		},
	}
	if err := wrapError(forbidden); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("typed forbidden error = %v", err)
	}
	if err := wrapError(dropbox.SDKInternalError{StatusCode: 403}); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("HTTP forbidden error = %v", err)
	}
	if err := wrapError(dropbox.SDKInternalError{StatusCode: 404}); !errors.Is(err, storagecore.ErrNotFound) {
		t.Fatalf("HTTP not-found error = %v", err)
	}

	lookup := &files.LookupError{Tagged: dropbox.Tagged{Tag: files.LookupErrorNotFound}}
	lookupErrors := []error{
		files.DownloadAPIError{EndpointError: &files.DownloadError{Path: lookup}},
		files.GetTemporaryLinkAPIError{EndpointError: &files.GetTemporaryLinkError{Path: lookup}},
		files.ListFolderAPIError{EndpointError: &files.ListFolderError{Path: lookup}},
		files.ListFolderContinueAPIError{EndpointError: &files.ListFolderContinueError{Path: lookup}},
		files.MoveV2APIError{EndpointError: &files.RelocationError{FromLookup: lookup}},
	}
	for index, typedErr := range lookupErrors {
		if err := wrapError(typedErr); !errors.Is(err, storagecore.ErrNotFound) {
			t.Fatalf("typed lookup error %d = %v", index, err)
		}
	}

	write := &files.WriteError{Tagged: dropbox.Tagged{Tag: files.WriteErrorMalformedPath}}
	writeErrors := []error{
		files.CreateFolderV2APIError{EndpointError: &files.CreateFolderError{Path: write}},
		files.MoveV2APIError{EndpointError: &files.RelocationError{To: write}},
		files.MoveV2APIError{EndpointError: &files.RelocationError{FromWrite: write}},
	}
	for index, typedErr := range writeErrors {
		if err := wrapError(typedErr); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("typed write error %d = %v", index, err)
		}
	}
}

// TestDropboxListContinuationIsIterative verifies long pagination chains do not consume call stack.
func TestDropboxListContinuationIsIterative(t *testing.T) {
	const pages = 10000
	sequence := make([]*files.ListFolderResult, pages)
	for i := range sequence {
		sequence[i] = &files.ListFolderResult{HasMore: i < pages-1, Cursor: "next"}
	}
	client := &fakeDropbox{continueSeq: sequence}
	d := &driver{client: client}
	var entries []storagecore.Entry
	if err := d.listContinue(context.Background(), files.NewListFolderContinueArg("first"), &entries); err != nil {
		t.Fatalf("listContinue: %v", err)
	}
	if len(client.continueArgs) != pages {
		t.Fatalf("continuation calls = %d, want %d", len(client.continueArgs), pages)
	}
}

// TestDropboxInvalidPathsAndThinWrappers covers validation before any SDK
// request and the background-context adapters omitted by the shared contract.
func TestDropboxInvalidPathsAndThinWrappers(t *testing.T) {
	d := &driver{}
	calls := []func() error{
		func() error { _, err := d.Get(nil, "../bad"); return err },
		func() error { return d.Put(nil, "../bad", nil) },
		func() error { return d.MakeDir(nil, "../bad") },
		func() error { return d.Delete(nil, "../bad") },
		func() error { _, err := d.Stat(nil, "../bad"); return err },
		func() error { _, err := d.Exists(nil, "../bad"); return err },
		func() error { _, err := d.List(nil, "../bad"); return err },
		func() error { _, err := d.ListPage(nil, "../bad", 0, 1); return err },
		func() error { return d.Walk(nil, "../bad", func(storagecore.Entry) error { return nil }) },
		func() error { return d.Copy(nil, "../bad", "dst") },
		func() error { return d.Copy(nil, "src", "../bad") },
		func() error { return d.Move(nil, "../bad", "dst") },
		func() error { return d.Move(nil, "src", "../bad") },
		func() error { _, err := d.URL(nil, "../bad"); return err },
	}
	for index, call := range calls {
		if err := call(); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("invalid-path call %d error = %v", index, err)
		}
	}
	if err := d.MakeDir(context.Background(), "../bad"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("MakeDir invalid path error = %v", err)
	}
	if _, err := d.ListPage(context.Background(), "../bad", 0, 1); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("ListPage invalid path error = %v", err)
	}
}

// TestDropboxCancellationAndHelperEdges covers operation cancellation and the
// stream, pagination, directory, and cleanup branches outside contract tests.
func TestDropboxCancellationAndHelperEdges(t *testing.T) {
	t.Run("canceled operations", func(t *testing.T) {
		d := &driver{client: &fakeDropbox{}, prefix: "pre"}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		calls := []func() error{
			func() error { _, err := d.Get(ctx, "file"); return err },
			func() error { return d.Put(ctx, "file", nil) },
			func() error { return d.MakeDir(ctx, "dir") },
			func() error { return d.Delete(ctx, "file") },
			func() error { _, err := d.Exists(ctx, "file"); return err },
			func() error { _, err := d.List(ctx, ""); return err },
			func() error { return d.Walk(ctx, "", func(storagecore.Entry) error { return nil }) },
			func() error { return d.Copy(ctx, "file", "copy") },
			func() error { return d.Move(ctx, "file", "moved") },
			func() error { _, err := d.URL(ctx, "file"); return err },
		}
		for index, call := range calls {
			if err := call(); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled call %d error = %v", index, err)
			}
		}
	})

	t.Run("root and callback guards", func(t *testing.T) {
		d := &driver{client: &fakeDropbox{}, prefix: "pre"}
		if _, err := d.Get(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Get root error = %v", err)
		}
		if err := d.Put(context.Background(), "", nil); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Put root error = %v", err)
		}
		if err := d.MakeDir(context.Background(), ""); err != nil {
			t.Fatalf("MakeDir root: %v", err)
		}
		if entry, err := d.Stat(context.Background(), ""); err != nil || !entry.IsDir {
			t.Fatalf("Stat root = %+v, %v", entry, err)
		}
		if exists, err := d.Exists(context.Background(), ""); err != nil || exists {
			t.Fatalf("Exists root = %v, %v", exists, err)
		}
		if err := d.Walk(context.Background(), "", nil); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("Walk nil callback error = %v", err)
		}
		if _, err := d.URL(context.Background(), ""); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("URL root error = %v", err)
		}
	})

	t.Run("directory creation failures", func(t *testing.T) {
		d := &driver{client: &fakeDropbox{metaErr: errors.New("lookup")}}
		if err := d.MakeDir(context.Background(), "dir"); err == nil {
			t.Fatal("MakeDir lookup returned nil error")
		}
		d = &driver{client: &fakeDropbox{metaErr: errNotFound{}, createErr: errors.New("create")}}
		if err := d.MakeDir(context.Background(), "dir"); err == nil {
			t.Fatal("MakeDir create returned nil error")
		}
		d = &driver{client: &fakeDropbox{metaOut: &files.FileMetadata{}}}
		if err := d.MakeDir(context.Background(), "dir"); !errors.Is(err, storagecore.ErrForbidden) {
			t.Fatalf("MakeDir over file error = %v", err)
		}
	})

	t.Run("continuation and helper failures", func(t *testing.T) {
		client := &fakeDropbox{
			listOut:     &files.ListFolderResult{HasMore: true, Cursor: "next"},
			continueErr: errors.New("continue"),
		}
		d := &driver{client: client}
		if _, err := d.List(context.Background(), ""); err == nil {
			t.Fatal("List continuation returned nil error")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		var entries []storagecore.Entry
		if err := d.appendEntries(ctx, []files.IsMetadata{&files.FileMetadata{}}, &entries); !errors.Is(err, context.Canceled) {
			t.Fatalf("appendEntries canceled error = %v", err)
		}
		if _, err := (&contextReader{ctx: ctx, reader: bytes.NewReader(nil)}).Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
			t.Fatalf("contextReader error = %v", err)
		}
		if _, err := copyContext(ctx, io.Discard, bytes.NewReader(nil)); !errors.Is(err, context.Canceled) {
			t.Fatalf("copyContext canceled error = %v", err)
		}
		writeErr := errors.New("write")
		if _, err := copyContext(context.Background(), dropboxFailingWriter{err: writeErr}, bytes.NewReader([]byte("x"))); !errors.Is(err, writeErr) {
			t.Fatalf("copyContext write error = %v", err)
		}
		if _, err := copyContext(context.Background(), dropboxShortWriter{}, bytes.NewReader([]byte("x"))); !errors.Is(err, io.ErrShortWrite) {
			t.Fatalf("copyContext short write error = %v", err)
		}
		primary := errors.New("primary")
		cleanup := errors.New("cleanup")
		if err := joinCleanup(primary, cleanup); !errors.Is(err, primary) || !errors.Is(err, cleanup) {
			t.Fatalf("joinCleanup error = %v", err)
		}
		if err := joinCleanup(nil, cleanup); !errors.Is(err, cleanup) {
			t.Fatalf("joinCleanup cleanup error = %v", err)
		}
	})
}

type dropboxFailingWriter struct {
	err error
}

// Write injects a destination failure.
func (w dropboxFailingWriter) Write([]byte) (int, error) { return 0, w.err }

type dropboxShortWriter struct{}

// Write accepts no bytes without error to exercise short-write handling.
func (dropboxShortWriter) Write([]byte) (int, error) { return 0, nil }

// TestDropboxPostSDKCancellation verifies cancellation wins when it arrives
// while a non-context-aware Dropbox SDK call is in flight.
func TestDropboxPostSDKCancellation(t *testing.T) {
	tests := []struct {
		name string
		call func(*driver, context.Context) error
		make func(context.CancelFunc) *fakeDropbox
	}{
		{
			name: "stat",
			call: func(d *driver, ctx context.Context) error { _, err := d.Stat(ctx, "file"); return err },
			make: func(cancel context.CancelFunc) *fakeDropbox {
				return &fakeDropbox{metaOut: &files.FileMetadata{}, metaHook: cancel}
			},
		},
		{
			name: "exists",
			call: func(d *driver, ctx context.Context) error { _, err := d.Exists(ctx, "file"); return err },
			make: func(cancel context.CancelFunc) *fakeDropbox {
				return &fakeDropbox{metaOut: &files.FileMetadata{}, metaHook: cancel}
			},
		},
		{
			name: "list",
			call: func(d *driver, ctx context.Context) error { _, err := d.List(ctx, ""); return err },
			make: func(cancel context.CancelFunc) *fakeDropbox { return &fakeDropbox{listHook: cancel} },
		},
		{
			name: "url",
			call: func(d *driver, ctx context.Context) error { _, err := d.URL(ctx, "file"); return err },
			make: func(cancel context.CancelFunc) *fakeDropbox { return &fakeDropbox{linkHook: cancel} },
		},
		{
			name: "delete metadata",
			call: func(d *driver, ctx context.Context) error { return d.Delete(ctx, "file") },
			make: func(cancel context.CancelFunc) *fakeDropbox {
				return &fakeDropbox{metaOut: &files.FileMetadata{}, metaHook: cancel}
			},
		},
		{
			name: "delete mutation",
			call: func(d *driver, ctx context.Context) error { return d.Delete(ctx, "file") },
			make: func(cancel context.CancelFunc) *fakeDropbox {
				return &fakeDropbox{metaOut: &files.FileMetadata{}, deleteHook: func(*files.DeleteArg) error { cancel(); return nil }}
			},
		},
		{
			name: "move mutation",
			call: func(d *driver, ctx context.Context) error { return d.Move(ctx, "file", "moved") },
			make: func(cancel context.CancelFunc) *fakeDropbox {
				return &fakeDropbox{
					metaByPath: map[string]files.IsMetadata{"/file": &files.FileMetadata{}},
					moveHook:   cancel,
				}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			d := &driver{client: test.make(cancel)}
			if err := test.call(d, ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// TestDropboxTransferAndConcurrentDirectoryEdges covers combined SDK cleanup,
// post-transfer cancellation, pagination, and concurrent folder creation.
func TestDropboxTransferAndConcurrentDirectoryEdges(t *testing.T) {
	t.Run("download error closes response", func(t *testing.T) {
		primary := errors.New("download")
		cleanup := errors.New("close")
		body := &trackedReadCloser{reader: strings.NewReader(""), closeErr: cleanup}
		d := &driver{client: &fakeDropbox{getErr: primary, getReader: body}}
		_, err := d.Get(context.Background(), "file")
		if !errors.Is(err, primary) || !errors.Is(err, cleanup) || !body.closed {
			t.Fatalf("Get combined error = %v closed=%v", err, body.closed)
		}
	})

	t.Run("post-copy cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		body := &cancelEOFReadCloser{cancel: cancel}
		d := &driver{client: &fakeDropbox{getReader: body}}
		if _, err := d.Get(ctx, "file"); !errors.Is(err, context.Canceled) {
			t.Fatalf("Get error = %v", err)
		}
	})

	t.Run("upload error after existing parent", func(t *testing.T) {
		putErr := errors.New("upload")
		client := &fakeDropbox{
			metaByPath: map[string]files.IsMetadata{"/pre": &files.FolderMetadata{}},
			putErr:     putErr,
		}
		d := &driver{client: client, prefix: "pre"}
		if err := d.Put(context.Background(), "file", nil); !errors.Is(err, putErr) {
			t.Fatalf("Put upload error = %v", err)
		}
	})

	t.Run("concurrent folder creator wins", func(t *testing.T) {
		createErr := errors.New("already exists")
		client := &fakeDropbox{
			metaSeq:    []files.IsMetadata{nil, &files.FolderMetadata{}},
			metaErrSeq: []error{errNotFound{}, nil},
			createErr:  createErr,
		}
		d := &driver{client: client}
		if err := d.MakeDir(context.Background(), "dir"); err != nil {
			t.Fatalf("MakeDir concurrent creator: %v", err)
		}
	})

	t.Run("pagination and prefix fallback", func(t *testing.T) {
		client := &fakeDropbox{listOut: &files.ListFolderResult{Entries: []files.IsMetadata{
			&files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/a"}},
			&files.FileMetadata{Metadata: files.Metadata{PathLower: "/pre/b"}},
		}}}
		d := &driver{client: client, prefix: "pre"}
		page, err := d.ListPage(context.Background(), "", 0, 1)
		if err != nil || len(page.Entries) != 1 || !page.HasMore {
			t.Fatalf("ListPage = %+v, %v", page, err)
		}
		if got := d.stripPrefix("unrelated/file"); got != "unrelated/file" {
			t.Fatalf("stripPrefix unrelated = %q", got)
		}
	})
}

// TestDropboxNestedCancellationEdges verifies pagination and directory repair
// recheck cancellation at each boundary around the context-free SDK methods.
func TestDropboxNestedCancellationEdges(t *testing.T) {
	t.Run("continuation boundaries", func(t *testing.T) {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		d := &driver{client: &fakeDropbox{}}
		var entries []storagecore.Entry
		if err := d.listContinue(canceled, files.NewListFolderContinueArg("cursor"), &entries); !errors.Is(err, context.Canceled) {
			t.Fatalf("listContinue initial cancellation = %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		d = &driver{client: &fakeDropbox{continueHook: cancel}}
		if err := d.listContinue(ctx, files.NewListFolderContinueArg("cursor"), &entries); !errors.Is(err, context.Canceled) {
			t.Fatalf("listContinue post-call cancellation = %v", err)
		}
		for _, cancelAt := range []int{3, 4} {
			ctx := &dropboxStepContext{Context: context.Background(), cancelAt: cancelAt}
			d = &driver{client: &fakeDropbox{continueOut: &files.ListFolderResult{Entries: []files.IsMetadata{&files.FileMetadata{}}}}}
			if err := d.listContinue(ctx, files.NewListFolderContinueArg("cursor"), &entries); !errors.Is(err, context.Canceled) {
				t.Fatalf("listContinue cancellation at %d = %v", cancelAt, err)
			}
		}
	})

	t.Run("initial page boundaries", func(t *testing.T) {
		for _, cancelAt := range []int{3, 4} {
			ctx := &dropboxStepContext{Context: context.Background(), cancelAt: cancelAt}
			d := &driver{client: &fakeDropbox{listOut: &files.ListFolderResult{Entries: []files.IsMetadata{&files.FileMetadata{}}}}}
			var entries []storagecore.Entry
			if err := d.listPage(ctx, files.NewListFolderArg(""), &entries); !errors.Is(err, context.Canceled) {
				t.Fatalf("listPage cancellation at %d = %v", cancelAt, err)
			}
		}
	})

	t.Run("directory creation boundaries", func(t *testing.T) {
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		d := &driver{client: &fakeDropbox{}}
		if err := d.ensureSingleDirectory(canceled, "/dir"); !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureSingleDirectory initial cancellation = %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		d = &driver{client: &fakeDropbox{metaHook: cancel}}
		if err := d.ensureSingleDirectory(ctx, "/dir"); !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureSingleDirectory lookup cancellation = %v", err)
		}

		ctx, cancel = context.WithCancel(context.Background())
		d = &driver{client: &fakeDropbox{metaErr: errNotFound{}, createHook: cancel}}
		if err := d.ensureSingleDirectory(ctx, "/dir"); !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureSingleDirectory create cancellation = %v", err)
		}

		ctx = &dropboxStepContext{Context: context.Background(), cancelAt: 4}
		d = &driver{client: &fakeDropbox{
			metaSeq:    []files.IsMetadata{nil, &files.FolderMetadata{}},
			metaErrSeq: []error{errNotFound{}, nil},
			createErr:  errors.New("already exists"),
		}}
		if err := d.ensureSingleDirectory(ctx, "/dir"); !errors.Is(err, context.Canceled) {
			t.Fatalf("ensureSingleDirectory repair cancellation = %v", err)
		}
	})

	t.Run("walk emission cancellation", func(t *testing.T) {
		ctx := &dropboxStepContext{Context: context.Background(), cancelAt: 5}
		d := &driver{client: &fakeDropbox{listOut: &files.ListFolderResult{Entries: []files.IsMetadata{
			&files.FileMetadata{Metadata: files.Metadata{PathDisplay: "/file"}},
		}}}}
		if err := d.walkPage(ctx, files.NewListFolderArg(""), func(storagecore.Entry) error { return nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("walkPage cancellation = %v", err)
		}
	})
}

type dropboxStepContext struct {
	context.Context
	calls    int
	cancelAt int
}

// Err begins returning context.Canceled at the configured observation count.
func (c *dropboxStepContext) Err() error {
	c.calls++
	if c.calls >= c.cancelAt {
		return context.Canceled
	}
	return nil
}

type cancelEOFReadCloser struct {
	cancel context.CancelFunc
	done   bool
}

// Read cancels while returning a complete final chunk so cancellation is
// observed after a successful copy rather than as a transfer error.
func (r *cancelEOFReadCloser) Read(p []byte) (int, error) {
	if r.done {
		return 0, io.EOF
	}
	r.done = true
	p[0] = 'x'
	r.cancel()
	return 1, io.EOF
}

// Close makes response cleanup succeed.
func (*cancelEOFReadCloser) Close() error { return nil }

// createPaths projects recorded folder arguments into their API paths for assertions.
func createPaths(args []*files.CreateFolderArg) []string {
	paths := make([]string, len(args))
	for i, arg := range args {
		paths[i] = arg.Path
	}
	return paths
}

// TestDropboxListingRejectsAliases verifies both supported metadata kinds preserve path identity.
func TestDropboxListingRejectsAliases(t *testing.T) {
	for _, entry := range []files.IsMetadata{
		&files.FileMetadata{Metadata: files.Metadata{PathDisplay: "/pre/report "}},
		&files.FolderMetadata{Metadata: files.Metadata{PathDisplay: "/pre/folder "}},
	} {
		disk := &driver{prefix: "pre", client: &fakeDropbox{
			listOut: &files.ListFolderResult{Entries: []files.IsMetadata{entry}},
		}}
		if _, err := disk.List(context.Background(), ""); !errors.Is(err, storagecore.ErrUnsupported) {
			t.Fatalf("List %T = %v", entry, err)
		}
	}
}

// TestDropboxBoundedDownload keeps the response open for the caller and supports early close.
func TestDropboxBoundedDownload(t *testing.T) {
	body := &trackedReadCloser{reader: strings.NewReader("download")}
	disk := &driver{client: &fakeDropbox{getReader: body}}
	reader, err := disk.ReadStream(t.Context(), "file.txt")
	if err != nil {
		t.Fatal(err)
	}
	contents, err := storagecore.ReadWithLimit(t.Context(), reader, 3)
	if contents != nil || !errors.Is(err, storagecore.ErrTooLarge) || body.closed {
		t.Fatalf("bounded read = %q, %v, closed = %v", contents, err, body.closed)
	}
	if err := reader.Close(); err != nil || !body.closed {
		t.Fatalf("close = %v, closed = %v", err, body.closed)
	}
}
