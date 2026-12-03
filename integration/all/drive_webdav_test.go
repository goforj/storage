//go:build integration

package all

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/googledrivestorage"
	"github.com/goforj/storage/driver/onedrivestorage"
	"github.com/goforj/storage/driver/webdavstorage"
	"github.com/goforj/storage/storagecore"
	"golang.org/x/net/webdav"
)

const driveFolderType = "application/vnd.google-apps.folder"

type fixtureItem struct {
	ID      string   `json:"id,omitempty"`
	Name    string   `json:"name"`
	MIME    string   `json:"mimeType,omitempty"`
	Parents []string `json:"parents,omitempty"`
	Trashed bool     `json:"trashed,omitempty"`
	data    []byte
}

type driveFixture struct {
	mu      sync.Mutex
	items   map[string]*fixtureItem
	counter int
}

// newDriveFixture starts with an existing root folder and isolated state for one contract run.
func newDriveFixture() *driveFixture {
	return &driveFixture{items: map[string]*fixtureItem{
		"root": {ID: "root", MIME: driveFolderType},
	}}
}

// TestGoogleDriveConcurrentWrites checks shared parent creation and concurrent writes to one name.
func TestGoogleDriveConcurrentWrites(t *testing.T) {
	if !integrationDriverEnabled("googledrive") {
		t.Skip("Google Drive integration disabled")
	}
	disk, cleanup := newGoogleDriveFixture(t)
	defer cleanup()
	ready := make(chan struct{})
	results := make(chan error, 8)
	for i := range cap(results) {
		go func() {
			<-ready
			results <- disk.Put(context.Background(), "reports/week-"+strconv.Itoa(i%3), []byte("report"))
		}()
	}
	close(ready)
	for range cap(results) {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	entries, err := disk.List(context.Background(), "reports")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("expected three unique reports, got %v", entries)
	}
}

// TestGoogleDriveCaseSensitiveMove keeps actual descendants protected and permits case-distinct siblings.
func TestGoogleDriveCaseSensitiveMove(t *testing.T) {
	if !integrationDriverEnabled("googledrive") {
		t.Skip("Google Drive integration disabled")
	}
	disk, cleanup := newGoogleDriveFixture(t)
	defer cleanup()
	if err := disk.Put(context.Background(), "reports/January", []byte("first month")); err != nil {
		t.Fatal(err)
	}
	if err := disk.MakeDir(context.Background(), "Reports"); err != nil {
		t.Fatal(err)
	}
	if err := disk.Move(context.Background(), "reports", "reports/subdir/reports"); !errors.Is(err, storagecore.ErrForbidden) {
		t.Fatalf("move into source descendant = %v", err)
	}
	if err := disk.Move(context.Background(), "reports", "Reports/archive"); err != nil {
		t.Fatal(err)
	}
	data, err := disk.Get(context.Background(), "Reports/archive/January")
	if err != nil || string(data) != "first month" {
		t.Fatalf("moved report = %q, %v", data, err)
	}
}

// fixtureToken represents a disposable authentication token checked by both provider fixtures.
func fixtureToken(context.Context) (string, error) { return "fixture", nil }

// newGoogleDriveFixture exercises Storage's Google Drive requests against a stateful HTTP fixture.
func newGoogleDriveFixture(t *testing.T) (storage.Storage, func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(newDriveFixture().google))
	t.Cleanup(server.Close)
	disk, err := storage.Build(context.Background(), googledrivestorage.Config{Endpoint: server.URL, TokenSource: fixtureToken})
	if err != nil {
		t.Fatal(err)
	}
	return disk, func() {}
}

// newOneDriveFixture verifies the explicit drive route used for SharePoint libraries.
func newOneDriveFixture(t *testing.T) (storage.Storage, func()) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(newDriveFixture().graph))
	t.Cleanup(server.Close)
	disk, err := storage.Build(context.Background(), onedrivestorage.Config{Endpoint: server.URL + "/v1.0", DriveID: "library", TokenSource: fixtureToken})
	if err != nil {
		t.Fatal(err)
	}
	return disk, func() {}
}

// newWebDAVFixture runs a real filesystem-backed WebDAV implementation.
func newWebDAVFixture(t *testing.T) (storage.Storage, func()) {
	t.Helper()
	disk, err := storage.Build(context.Background(), webDAVFixtureConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	return disk, func() {}
}

// webDAVFixtureConfig selects either the explicitly configured test server or an embedded one.
func webDAVFixtureConfig(t *testing.T) webdavstorage.Config {
	t.Helper()
	if endpoint := os.Getenv("STORAGE_TEST_WEBDAV_URL"); endpoint != "" {
		return webdavstorage.Config{
			Endpoint: endpoint, User: os.Getenv("STORAGE_TEST_WEBDAV_USER"), Password: os.Getenv("STORAGE_TEST_WEBDAV_PASSWORD"),
		}
	}
	handler := &webdav.Handler{Prefix: "/files", FileSystem: webdav.Dir(t.TempDir()), LockSystem: webdav.NewMemLS()}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, ok := r.BasicAuth(); !ok || user != "fixture" || password != "dav" {
			http.Error(w, "invalid fixture credentials", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return webdavstorage.Config{Endpoint: server.URL + "/files/", User: "fixture", Password: "dav"}
}

// fixtureResponse writes a provider response with the expected media type.
func fixtureResponse(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

// create assigns a stable provider ID.
func (f *driveFixture) create(file fixtureItem) *fixtureItem {
	f.counter++
	file.ID = strconv.Itoa(f.counter)
	f.items[file.ID] = &file
	return &file
}

// children enumerates direct, visible children of a folder ID.
func (f *driveFixture) children(id string) []*fixtureItem {
	var children []*fixtureItem
	for _, file := range f.items {
		if !file.Trashed && len(file.Parents) == 1 && file.Parents[0] == id {
			children = append(children, file)
		}
	}
	return children
}

// child resolves one case-sensitive name for the Graph fixture's folder tree.
func (f *driveFixture) child(id, name string) *fixtureItem {
	for _, file := range f.children(id) {
		if file.Name == name {
			return file
		}
	}
	return nil
}

// google verifies the method, routing, shared-drive flag, and bearer token for each request.
func (f *driveFixture) google(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer fixture" {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	if query.Get("supportsAllDrives") != "true" {
		http.Error(w, "missing shared drive flag", http.StatusBadRequest)
		return
	}
	if p, ok := strings.CutPrefix(r.URL.Path, "/upload/drive/v3/files"); ok {
		f.googleUpload(w, r, strings.TrimPrefix(p, "/"))
		return
	}
	if r.URL.Path == "/drive/v3/files" {
		if r.Method == http.MethodPost {
			var file fixtureItem
			if err := json.NewDecoder(r.Body).Decode(&file); err != nil || file.MIME != driveFolderType {
				http.Error(w, "invalid folder", http.StatusBadRequest)
				return
			}
			fixtureResponse(w, f.create(file))
			return
		}
		parent, rest, ok := strings.Cut(strings.TrimPrefix(query.Get("q"), "'"), "' in parents and trashed = false")
		if r.Method != http.MethodGet || !ok || query.Get("includeItemsFromAllDrives") != "true" {
			http.Error(w, "invalid child query", http.StatusBadRequest)
			return
		}
		name := strings.TrimSuffix(strings.TrimPrefix(rest, " and name = '"), "'")
		results := []map[string]any{}
		for _, file := range f.children(parent) {
			if name == "" || file.Name == name {
				results = append(results, map[string]any{
					"id": file.ID, "name": file.Name, "mimeType": file.MIME, "size": strconv.Itoa(len(file.data)), "parents": file.Parents,
				})
			}
		}
		fixtureResponse(w, map[string]any{"files": results})
		return
	}
	id, suffix, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/drive/v3/files/"), "/")
	file := f.items[id]
	if file == nil || file.Trashed {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.Method == http.MethodGet && query.Get("alt") == "media":
		_, _ = w.Write(file.data)
	case r.Method == http.MethodPost && suffix == "copy":
		var input fixtureItem
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad copy", http.StatusBadRequest)
			return
		}
		input.MIME, input.data = file.MIME, file.data
		fixtureResponse(w, f.create(input))
	case r.Method == http.MethodPatch:
		var input fixtureItem
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad patch", http.StatusBadRequest)
			return
		}
		if input.Name != "" {
			file.Name = input.Name
		}
		if parent := query.Get("addParents"); parent != "" {
			if len(file.Parents) != 1 || query.Get("removeParents") != file.Parents[0] {
				http.Error(w, "incorrect source parent", http.StatusConflict)
				return
			}
			file.Parents = []string{parent}
		}
		file.Trashed = input.Trashed
		fixtureResponse(w, file)
	default:
		http.NotFound(w, r)
	}
}

// googleUpload parses the real multipart framing used for Google Drive media uploads.
func (f *driveFixture) googleUpload(w http.ResponseWriter, r *http.Request, id string) {
	typ, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "multipart/related" || r.URL.Query().Get("uploadType") != "multipart" {
		http.Error(w, "invalid upload type", http.StatusBadRequest)
		return
	}
	reader := multipart.NewReader(r.Body, params["boundary"])
	meta, err := reader.NextPart()
	if err != nil {
		http.Error(w, "missing metadata", http.StatusBadRequest)
		return
	}
	var input fixtureItem
	if err := json.NewDecoder(meta).Decode(&input); err != nil {
		http.Error(w, "invalid metadata", http.StatusBadRequest)
		return
	}
	part, err := reader.NextPart()
	if err != nil {
		http.Error(w, "missing media", http.StatusBadRequest)
		return
	}
	data, err := io.ReadAll(part)
	if err != nil {
		http.Error(w, "invalid media", http.StatusBadRequest)
		return
	}
	switch {
	case r.Method == http.MethodPost && id == "":
		input.data = data
		fixtureResponse(w, f.create(input))
	case r.Method == http.MethodPatch && f.items[id] != nil:
		f.items[id].data = data
		fixtureResponse(w, f.items[id])
	default:
		http.NotFound(w, r)
	}
}

// graphItem encodes the file or folder facet used by Microsoft Graph.
func graphItem(file *fixtureItem) map[string]any {
	body := map[string]any{"id": file.ID, "name": file.Name, "size": len(file.data), "eTag": "revision"}
	facet := "file"
	if file.MIME == driveFolderType {
		facet = "folder"
	}
	body[facet] = struct{}{}
	return body
}

// graph routes metadata, children, content, and mutations inside a single document library.
func (f *driveFixture) graph(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer fixture" {
		http.Error(w, "missing bearer token", http.StatusUnauthorized)
		return
	}
	p, ok := strings.CutPrefix(r.URL.Path, "/v1.0/drives/library/")
	if !ok {
		p, ok = strings.CutPrefix(r.URL.Path, "/v1.0/me/drive/")
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	if p == "root" {
		fixtureResponse(w, graphItem(f.items["root"]))
		return
	}
	if relative, ok := strings.CutPrefix(p, "root:/"); ok {
		name, uploading := strings.CutSuffix(relative, ":/content")
		parts := strings.Split(name, "/")
		parent := f.items["root"]
		for _, part := range parts[:len(parts)-1] {
			parent = f.child(parent.ID, part)
			if parent == nil || parent.MIME != driveFolderType {
				http.NotFound(w, r)
				return
			}
		}
		leaf := parts[len(parts)-1]
		file := f.child(parent.ID, leaf)
		if uploading && r.Method == http.MethodPut && file == nil {
			if r.Header.Get("If-None-Match") != "*" {
				http.Error(w, "unsafe creation", http.StatusBadRequest)
				return
			}
			data, _ := io.ReadAll(r.Body)
			fixtureResponse(w, graphItem(f.create(fixtureItem{Name: leaf, Parents: []string{parent.ID}, data: data})))
			return
		}
		if file == nil {
			http.NotFound(w, r)
			return
		}
		fixtureResponse(w, graphItem(file))
		return
	}
	id, action, _ := strings.Cut(strings.TrimPrefix(p, "items/"), "/")
	file := f.items[id]
	if file == nil || file.Trashed {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodPatch || r.Method == http.MethodDelete ||
		(r.Method == http.MethodPut && action == "content") {
		if r.Header.Get("If-Match") != "revision" {
			http.Error(w, "missing revision", http.StatusPreconditionFailed)
			return
		}
	}
	switch {
	case action == "children" && r.Method == http.MethodGet:
		children := []map[string]any{}
		for _, child := range f.children(id) {
			children = append(children, graphItem(child))
		}
		fixtureResponse(w, map[string]any{"value": children})
	case action == "children" && r.Method == http.MethodPost:
		var input fixtureItem
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, "bad folder", http.StatusBadRequest)
			return
		}
		input.Parents, input.MIME = []string{id}, driveFolderType
		fixtureResponse(w, graphItem(f.create(input)))
	case action == "content" && r.Method == http.MethodGet:
		_, _ = w.Write(file.data)
	case action == "content" && r.Method == http.MethodPut:
		file.data, _ = io.ReadAll(r.Body)
		fixtureResponse(w, graphItem(file))
	case action == "" && r.Method == http.MethodDelete:
		file.Trashed = true
		w.WriteHeader(http.StatusNoContent)
	case action == "" && r.Method == http.MethodPatch:
		var input struct {
			Name            string
			ParentReference struct{ ID string }
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || f.items[input.ParentReference.ID] == nil {
			http.Error(w, "invalid move", http.StatusBadRequest)
			return
		}
		file.Name, file.Parents = input.Name, []string{input.ParentReference.ID}
		fixtureResponse(w, graphItem(file))
	default:
		http.Error(w, fmt.Sprintf("unexpected fixture request %s %s", r.Method, r.URL.Path), http.StatusNotFound)
	}
}

// TestGoogleDriveAmbiguousNames keeps duplicate-name mutations from picking a file.
func TestGoogleDriveAmbiguousNames(t *testing.T) {
	if !integrationDriverEnabled("googledrive") {
		t.Skip("Google Drive integration disabled")
	}
	fixture := newDriveFixture()
	first := fixture.create(fixtureItem{Name: "duplicate", Parents: []string{"root"}, data: []byte("first")})
	second := fixture.create(fixtureItem{Name: "duplicate", Parents: []string{"root"}, data: []byte("second")})
	server := httptest.NewServer(http.HandlerFunc(fixture.google))
	t.Cleanup(server.Close)
	disk, err := storage.Build(context.Background(), googledrivestorage.Config{Endpoint: server.URL, TokenSource: fixtureToken})
	if err != nil {
		t.Fatal(err)
	}
	if err := disk.Delete(context.Background(), "duplicate"); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("delete duplicate = %v", err)
	}
	if err := disk.Put(context.Background(), "duplicate", []byte("overwrite")); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("overwrite duplicate = %v", err)
	}
	if _, err := disk.List(context.Background(), ""); !errors.Is(err, storage.ErrConflict) {
		t.Fatalf("list duplicates = %v", err)
	}
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	if first.Trashed || second.Trashed || string(first.data) != "first" || string(second.data) != "second" {
		t.Fatal("ambiguous operation mutated one of the existing files")
	}
}

// TestPersonalOneDrive selects the signed-in user's drive when no drive ID is configured.
func TestPersonalOneDrive(t *testing.T) {
	if !integrationDriverEnabled("onedrive") {
		t.Skip("OneDrive integration disabled")
	}
	fixture := newDriveFixture()
	fixture.create(fixtureItem{Name: "hello", Parents: []string{"root"}, data: []byte("personal")})
	server := httptest.NewServer(http.HandlerFunc(fixture.graph))
	t.Cleanup(server.Close)
	disk, err := onedrivestorage.New(context.Background(), onedrivestorage.Config{Endpoint: server.URL + "/v1.0", TokenSource: fixtureToken})
	if err != nil {
		t.Fatal(err)
	}
	if content, err := disk.Get(context.Background(), "hello"); err != nil || string(content) != "personal" {
		t.Fatalf("personal drive read = %q, %v", content, err)
	}
}

// TestDirectWebDAV covers the synchronous API that the three native drivers share.
func TestDirectWebDAV(t *testing.T) {
	if !integrationDriverEnabled("webdav") || os.Getenv("STORAGE_TEST_WEBDAV_URL") != "" {
		t.Skip("standalone WebDAV test needs an isolated fixture")
	}
	disk, err := webdavstorage.New(context.Background(), webDAVFixtureConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []func() error{
		func() error { return disk.MakeDir(context.Background(), "folder") },
		func() error { return disk.Put(context.Background(), "folder/file", []byte("payload")) },
		func() error { return disk.Copy(context.Background(), "folder/file", "folder/copy") },
		func() error { return disk.Move(context.Background(), "folder/copy", "folder/archive") },
		func() error { return disk.Delete(context.Background(), "folder/archive") },
	} {
		if err := action(); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := disk.Get(context.Background(), "folder/file"); err != nil || string(got) != "payload" {
		t.Fatalf("Get = %q, %v", got, err)
	}
	if entry, err := disk.Stat(context.Background(), "folder/file"); err != nil || entry.Path != "folder/file" || entry.IsDir {
		t.Fatalf("Stat = %+v, %v", entry, err)
	}
	if present, err := disk.Exists(context.Background(), "folder/archive"); err != nil || present {
		t.Fatalf("Exists after delete = %t, %v", present, err)
	}
	if entries, err := disk.List(context.Background(), "folder"); err != nil || len(entries) != 1 || entries[0].Path != "folder/file" {
		t.Fatalf("List = %v, %v", entries, err)
	}
	if page, err := disk.(storagecore.PagedStorage).ListPage(context.Background(), "folder", 0, 1); err != nil || len(page.Entries) != 1 {
		t.Fatalf("ListPage = %+v, %v", page, err)
	}
	stop := errors.New("stop walk")
	for _, name := range []string{"folder", "folder/file"} {
		if err := disk.Walk(context.Background(), name, func(storagecore.Entry) error { return stop }); !errors.Is(err, stop) {
			t.Fatalf("Walk(%q) = %v", name, err)
		}
	}
	if err := disk.Move(context.Background(), "folder", "folder/child"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("move beneath source = %v", err)
	}
	if err := disk.Copy(context.Background(), "folder", "copy"); !errors.Is(err, storage.ErrUnsupported) {
		t.Fatalf("copy directory = %v", err)
	}
	if err := disk.Copy(context.Background(), "folder/file", "folder/file"); err != nil {
		t.Fatalf("copy to itself = %v", err)
	}
	if _, err := disk.URL(context.Background(), "folder/file"); !errors.Is(err, storage.ErrUnsupported) {
		t.Fatalf("private WebDAV URL = %v", err)
	}
	if err := disk.Delete(context.Background(), "/"); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("root deletion = %v", err)
	}
	if err := disk.Put(context.Background(), "folder/file/child", nil); !errors.Is(err, storage.ErrForbidden) {
		t.Fatalf("writing through a file = %v", err)
	}
}
