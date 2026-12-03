// Package googledrivestorage connects Storage to ordinary Google Drive files and folders.
package googledrivestorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"

	"github.com/goforj/storage/storagecore"
)

// Config scopes the disk to a Google Drive folder or Shared Drive.
//
// Provide a token source and the folder or Shared Drive ID. Duplicate names within a folder return ErrConflict. Share one disk handle to coordinate concurrent writes to the same path. Coordinate writers that use separate handles or processes in your application. Workspace documents and shortcuts need provider-specific handling.
// @group Driver Config
//
// Example: configure Google Drive
//
//	cfg := googledrivestorage.Config{
//			FolderID: "backup-folder-id",
//			TokenSource: func(context.Context) (string, error) {
//				return os.Getenv("GOOGLE_DRIVE_ACCESS_TOKEN"), nil
//			},
//		}
//	_ = cfg
type Config struct {
	FolderID      string
	SharedDriveID string
	TokenSource   storagecore.RemoteTokenSource
	Endpoint      string
}

// DriverName identifies the Google Drive driver.
// @group Driver Config
//
// Example: identify the registered driver
//
//	fmt.Println((googledrivestorage.Config{}).DriverName())
//	// Output: googledrive
func (Config) DriverName() string { return "googledrive" }

// ResolvedConfig carries the configured root and token source to the factory.
// @group Driver Config
//
// Example: inspect the resolved driver name
//
//	fmt.Println((googledrivestorage.Config{}).ResolvedConfig().Driver)
//	// Output: googledrive
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver: c.DriverName(), GoogleDriveFolderID: c.FolderID, GoogleSharedDriveID: c.SharedDriveID,
		RemoteAccessToken: &c.TokenSource, RemoteEndpoint: c.Endpoint,
	}
}

// init registers the Google Drive factory.
func init() { storagecore.RegisterDriver((Config{}).DriverName(), open) }

// New builds a disk that obtains a fresh bearer token for each request.
// @group Driver Constructors
//
// Example: initialize Google Drive
//
//	cfg := googledrivestorage.Config{
//			FolderID: "backup-folder-id",
//			TokenSource: func(context.Context) (string, error) {
//				return os.Getenv("GOOGLE_DRIVE_ACCESS_TOKEN"), nil
//			},
//		}
//	disk, err := googledrivestorage.New(cfg)
//	if err != nil {
//		log.Fatal(err)
//	}
//	_ = disk
func New(cfg Config) (storagecore.Storage, error) {
	return open(context.Background(), cfg.ResolvedConfig())
}

// open scopes requests to the selected folder or the drive root.
func open(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.RemoteAccessToken == nil || *cfg.RemoteAccessToken == nil {
		return nil, fmt.Errorf("%w: Google Drive requires a token source", storagecore.ErrForbidden)
	}
	endpoint := cfg.RemoteEndpoint
	if endpoint == "" {
		endpoint = "https://www.googleapis.com"
	}
	client, err := storagecore.NewRemoteHTTP(endpoint, storagecore.RemoteBearer(cfg.RemoteAccessToken), false)
	if err != nil {
		return nil, err
	}
	root := cfg.GoogleDriveFolderID
	if root == "" {
		root = cfg.GoogleSharedDriveID
	}
	if root == "" {
		root = "root"
	}
	return storagecore.NewRemotePathStorage(&backend{http: client, root: root, drive: cfg.GoogleSharedDriveID}, false), nil
}

const folderType = "application/vnd.google-apps.folder"

type item struct {
	ID      string   `json:"id,omitempty"`
	Name    string   `json:"name,omitempty"`
	Type    string   `json:"mimeType,omitempty"`
	Size    int64    `json:"size,string,omitempty"`
	Parents []string `json:"parents,omitempty"`
	Trashed bool     `json:"trashed,omitempty"`
}

type backend struct {
	http  *storagecore.RemoteHTTP
	root  string
	drive string

	destinationsMu sync.Mutex
	destinations   map[destinationKey]chan struct{}
}

type destinationKey struct {
	parentID string
	name     string
}

type destination struct {
	parent   item
	existing item
	release  func()
}

// lockDestination prevents simultaneous writes through this disk from creating duplicate siblings.
func (d *backend) lockDestination(ctx context.Context, key destinationKey) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		d.destinationsMu.Lock()
		pending := d.destinations[key]
		if pending == nil {
			if d.destinations == nil {
				d.destinations = make(map[destinationKey]chan struct{})
			}
			pending = make(chan struct{})
			d.destinations[key] = pending
			d.destinationsMu.Unlock()
			return func() {
				d.destinationsMu.Lock()
				delete(d.destinations, key)
				close(pending)
				d.destinationsMu.Unlock()
			}, nil
		}
		d.destinationsMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-pending:
		}
	}
}

// itemURL constructs the metadata or media address for one exact file ID.
func (d *backend) itemURL(id string, query url.Values) string {
	query.Set("supportsAllDrives", "true")
	return d.http.URL("drive/v3/files/" + url.PathEscape(id) + "?" + query.Encode())
}

// literal escapes Google Drive query values independently of URL encoding.
func literal(text string) string {
	return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'").Replace(text) + "'"
}

// children searches within one stable parent ID and follows Drive page tokens.
func (d *backend) children(ctx context.Context, parent, name string) ([]item, error) {
	query := url.Values{
		"q":                 {literal(parent) + " in parents and trashed = false"},
		"fields":            {"nextPageToken,incompleteSearch,files(id,name,mimeType,size,parents)"},
		"pageSize":          {"100"},
		"supportsAllDrives": {"true"}, "includeItemsFromAllDrives": {"true"},
	}
	if d.drive != "" {
		query.Set("corpora", "drive")
		query.Set("driveId", d.drive)
	}
	if name != "" {
		query.Set("q", query.Get("q")+" and name = "+literal(name))
	}
	var entries []item
	seen := make(map[string]bool)
	for {
		var result struct {
			Next       string `json:"nextPageToken"`
			Incomplete bool   `json:"incompleteSearch"`
			Files      []item `json:"files"`
		}
		err := d.json(ctx, http.MethodGet, d.http.URL("drive/v3/files?"+query.Encode()), nil, &result)
		if err != nil {
			return nil, err
		}
		if result.Incomplete {
			return nil, fmt.Errorf("%w: Google Drive listing is incomplete", storagecore.ErrConflict)
		}
		for _, file := range result.Files {
			if file.ID == "" {
				return nil, fmt.Errorf("storage: Google Drive listing omitted a file ID")
			}
			if name == "" || file.Name == name {
				entries = append(entries, file)
			}
		}
		if result.Next == "" {
			return entries, nil
		}
		if seen[result.Next] {
			return nil, fmt.Errorf("storage: repeated Google Drive page token")
		}
		seen[result.Next] = true
		query.Set("pageToken", result.Next)
	}
}

// resolve walks folder IDs and refuses every ambiguous path component.
func (d *backend) resolve(ctx context.Context, name string) (item, error) {
	current := item{ID: d.root, Type: folderType}
	if name == "" || name == "." {
		return current, nil
	}
	for _, part := range strings.Split(name, "/") {
		if current.Type != folderType {
			return item{}, storagecore.ErrNotFound
		}
		found, err := d.children(ctx, current.ID, part)
		if err != nil {
			return item{}, err
		}
		switch len(found) {
		case 0:
			return item{}, storagecore.ErrNotFound
		case 1:
			current = found[0]
		default:
			return item{}, fmt.Errorf("%w: duplicate Google Drive name %q", storagecore.ErrConflict, part)
		}
	}
	return current, nil
}

// Stat identifies files and folders without requesting their contents.
func (d *backend) Stat(ctx context.Context, name string) (storagecore.Entry, error) {
	file, err := d.resolve(ctx, name)
	if err != nil {
		return storagecore.Entry{}, err
	}
	if file.Type != folderType {
		if err := binaryFile(file); err != nil {
			return storagecore.Entry{}, err
		}
	}
	return storagecore.Entry{Size: file.Size, IsDir: file.Type == folderType}, nil
}

// List returns immediate children and defers portable-name checks to Storage.
func (d *backend) List(ctx context.Context, name string) ([]storagecore.Entry, error) {
	parent, err := d.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if parent.Type != folderType {
		return nil, storagecore.ErrForbidden
	}
	found, err := d.children(ctx, parent.ID, "")
	if err != nil {
		return nil, err
	}
	entries := make([]storagecore.Entry, 0, len(found))
	for _, child := range found {
		if child.Type != folderType && binaryFile(child) != nil {
			continue
		}
		entries = append(entries, storagecore.Entry{Path: child.Name, Size: child.Size, IsDir: child.Type == folderType})
	}
	return entries, nil
}

// binaryFile accepts ordinary uploaded files and preserves native documents and shortcuts.
func binaryFile(file item) error {
	if strings.HasPrefix(file.Type, "application/vnd.google-apps.") {
		return fmt.Errorf("%w: Google Drive entry is not an ordinary file", storagecore.ErrUnsupported)
	}
	return nil
}

// Get reads the bytes of an ordinary file by its resolved ID.
func (d *backend) Get(ctx context.Context, name string) ([]byte, error) {
	file, err := d.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if err := binaryFile(file); err != nil {
		return nil, err
	}
	resp, err := d.http.Request(ctx, http.MethodGet, d.itemURL(file.ID, url.Values{"alt": {"media"}}), nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// destination keeps one parent ID and child name reserved until the caller completes its write.
func (d *backend) destination(ctx context.Context, name string) (destination, error) {
	parent, err := d.resolve(ctx, path.Dir(name))
	if err != nil {
		return destination{}, err
	}
	if parent.Type != folderType {
		return destination{}, storagecore.ErrForbidden
	}
	child := path.Base(name)
	release, err := d.lockDestination(ctx, destinationKey{parentID: parent.ID, name: child})
	if err != nil {
		return destination{}, err
	}
	found, err := d.children(ctx, parent.ID, child)
	if err != nil {
		release()
		return destination{}, err
	}
	result := destination{parent: parent, release: release}
	switch len(found) {
	case 0:
		return result, nil
	case 1:
		result.existing = found[0]
		return result, nil
	default:
		release()
		return destination{}, storagecore.ErrConflict
	}
}

// Put updates a resolved file ID or creates an ordinary file inside its parent.
func (d *backend) Put(ctx context.Context, name string, data []byte) error {
	dest, err := d.destination(ctx, name)
	if err != nil {
		return err
	}
	defer dest.release()
	method, endpoint := http.MethodPost, "upload/drive/v3/files"
	info := item{Name: path.Base(name), Parents: []string{dest.parent.ID}}
	if dest.existing.ID != "" {
		if err := binaryFile(dest.existing); err != nil {
			return err
		}
		method, endpoint = http.MethodPatch, endpoint+"/"+url.PathEscape(dest.existing.ID)
		info = item{}
	}
	return d.upload(ctx, method, endpoint, info, data)
}

// upload uses resumable upload initiation for large files and multipart creation for small files.
func (d *backend) upload(ctx context.Context, method, endpoint string, info item, data []byte) error {
	metadata, err := json.Marshal(info)
	if err != nil {
		return err
	}
	if len(data) > 5_000_000 {
		resp, err := d.http.Request(ctx, method, d.http.URL(endpoint+"?supportsAllDrives=true&uploadType=resumable"),
			bytes.NewReader(metadata), http.Header{
				"Content-Type": {"application/json"}, "X-Upload-Content-Type": {"application/octet-stream"},
				"X-Upload-Content-Length": {strconv.Itoa(len(data))},
			})
		if err != nil {
			return err
		}
		location := resp.Header.Get("Location")
		resp.Body.Close()
		result, err := d.http.Request(ctx, http.MethodPut, location, bytes.NewReader(data), http.Header{"Content-Type": {"application/octet-stream"}})
		if err != nil {
			return err
		}
		return result.Body.Close()
	}
	var prefix bytes.Buffer
	mp := multipart.NewWriter(&prefix)
	meta, err := mp.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json; charset=UTF-8"}})
	if err != nil {
		return err
	}
	if _, err := meta.Write(metadata); err != nil {
		return err
	}
	media, err := mp.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/octet-stream"}})
	if err != nil {
		return err
	}
	if _, err := media.Write(data); err != nil {
		return err
	}
	if err := mp.Close(); err != nil {
		return err
	}
	typ := "multipart/related; boundary=" + mp.Boundary()
	body := bytes.NewReader(prefix.Bytes())
	resp, err := d.http.Request(ctx, method, d.http.URL(endpoint+"?supportsAllDrives=true&uploadType=multipart"), body, http.Header{"Content-Type": {typ}})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// MakeDir creates a folder under an existing parent.
func (d *backend) MakeDir(ctx context.Context, name string) error {
	dest, err := d.destination(ctx, name)
	if err != nil {
		return err
	}
	defer dest.release()
	if dest.existing.ID != "" {
		return storagecore.ErrConflict
	}
	return d.json(ctx, http.MethodPost, d.http.URL("drive/v3/files?supportsAllDrives=true"),
		item{Name: path.Base(name), Type: folderType, Parents: []string{dest.parent.ID}}, nil)
}

// Delete moves ordinary files to the trash and rejects recursive folder deletion.
func (d *backend) Delete(ctx context.Context, name string) error {
	file, err := d.resolve(ctx, name)
	if err != nil {
		return err
	}
	if err := binaryFile(file); err != nil {
		return err
	}
	return d.json(ctx, http.MethodPatch, d.itemURL(file.ID, url.Values{}), item{Trashed: true}, nil)
}

// Copy creates a provider-side copy at a currently unused destination.
func (d *backend) Copy(ctx context.Context, src, dst string) error {
	file, err := d.resolve(ctx, src)
	if err != nil {
		return err
	}
	if err := binaryFile(file); err != nil {
		return err
	}
	dest, err := d.destination(ctx, dst)
	if err != nil {
		return err
	}
	defer dest.release()
	if dest.existing.ID != "" {
		return storagecore.ErrConflict
	}
	return d.json(ctx, http.MethodPost, d.http.URL("drive/v3/files/"+url.PathEscape(file.ID)+"/copy?supportsAllDrives=true"),
		item{Name: path.Base(dst), Parents: []string{dest.parent.ID}}, nil)
}

// Move updates the resolved item's parent and name without deleting a destination.
func (d *backend) Move(ctx context.Context, src, dst string) error {
	file, err := d.resolve(ctx, src)
	if err != nil {
		return err
	}
	if file.Type != folderType {
		if err := binaryFile(file); err != nil {
			return err
		}
	}
	dest, err := d.destination(ctx, dst)
	if err != nil {
		return err
	}
	defer dest.release()
	if dest.existing.ID != "" {
		return storagecore.ErrConflict
	}
	sourceParent, err := d.resolve(ctx, path.Dir(src))
	if err != nil {
		return err
	}
	query := url.Values{}
	if sourceParent.ID != dest.parent.ID {
		query.Set("addParents", dest.parent.ID)
		query.Set("removeParents", sourceParent.ID)
	}
	return d.json(ctx, http.MethodPatch, d.itemURL(file.ID, query), item{Name: path.Base(dst)}, nil)
}

// json sends or decodes Drive metadata while closing every response.
func (d *backend) json(ctx context.Context, method, target string, input, output any) error {
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
	}
	resp, err := d.http.Request(ctx, method, target, body, http.Header{"Content-Type": {"application/json"}})
	if err != nil {
		return err
	}
	if output == nil {
		_, err := io.Copy(io.Discard, resp.Body)
		return errors.Join(err, resp.Body.Close())
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(output)
}
