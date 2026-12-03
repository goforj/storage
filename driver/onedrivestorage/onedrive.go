// Package onedrivestorage connects Storage to OneDrive and SharePoint document libraries.
package onedrivestorage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"

	"github.com/goforj/storage/storagecore"
)

// Config scopes Graph operations to one drive and optionally an existing folder.
// An empty DriveID selects the signed-in user's OneDrive.
//
// Provide a Microsoft Graph token source. For SharePoint files, use the document library's drive ID. Uploads and copies are limited to 250 MB.
// @group Driver Config
//
// Example: configure OneDrive
//
//	cfg := onedrivestorage.Config{
//			DriveID: "document-library-id",
//			TokenSource: func(context.Context) (string, error) {
//				return os.Getenv("ONEDRIVE_ACCESS_TOKEN"), nil
//			},
//		}
//	_ = cfg
type Config struct {
	DriveID     string
	FolderID    string
	TokenSource storagecore.RemoteTokenSource
	Endpoint    string
}

// DriverName identifies the OneDrive driver.
// @group Driver Config
//
// Example: identify the registered driver
//
//	fmt.Println((onedrivestorage.Config{}).DriverName())
//	// Output: onedrive
func (Config) DriverName() string { return "onedrive" }

// ResolvedConfig carries the Graph drive, folder, and token source to the factory.
// @group Driver Config
//
// Example: inspect the resolved driver name
//
//	fmt.Println((onedrivestorage.Config{}).ResolvedConfig().Driver)
//	// Output: onedrive
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver: c.DriverName(), OneDriveID: c.DriveID, OneDriveFolderID: c.FolderID,
		RemoteAccessToken: &c.TokenSource, RemoteEndpoint: c.Endpoint,
	}
}

// init registers the Graph driver factory.
func init() { storagecore.RegisterDriver((Config{}).DriverName(), open) }

// New prepares a disk using a caller-managed Graph credential.
// @group Driver Constructors
//
// Example: initialize OneDrive
//
//	cfg := onedrivestorage.Config{
//			DriveID: "document-library-id",
//			TokenSource: func(context.Context) (string, error) {
//				return os.Getenv("ONEDRIVE_ACCESS_TOKEN"), nil
//			},
//		}
//	disk, err := onedrivestorage.New(cfg)
//	if err != nil {
//		log.Fatal(err)
//	}
//	_ = disk
func New(cfg Config) (storagecore.Storage, error) {
	return open(context.Background(), cfg.ResolvedConfig())
}

// open constructs the Graph scope without requesting credentials or contacting Microsoft.
func open(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.RemoteAccessToken == nil || *cfg.RemoteAccessToken == nil {
		return nil, fmt.Errorf("%w: OneDrive requires a token source", storagecore.ErrForbidden)
	}
	endpoint := cfg.RemoteEndpoint
	if endpoint == "" {
		endpoint = "https://graph.microsoft.com/v1.0"
	}
	client, err := storagecore.NewRemoteHTTP(endpoint, storagecore.RemoteBearer(cfg.RemoteAccessToken), true)
	if err != nil {
		return nil, err
	}
	drive := "me/drive"
	if cfg.OneDriveID != "" {
		drive = "drives/" + url.PathEscape(cfg.OneDriveID)
	}
	return storagecore.NewRemotePathStorage(&backend{http: client, drive: drive, folder: cfg.OneDriveFolderID}, true), nil
}

// maxFileSize is the documented limit for Graph single-request uploads.
const maxFileSize = 250_000_000

type item struct {
	ID     string    `json:"id"`
	Name   string    `json:"name"`
	Size   int64     `json:"size"`
	ETag   string    `json:"eTag"`
	Folder *struct{} `json:"folder"`
	File   *struct{} `json:"file"`
	Remote *struct{} `json:"remoteItem"`
}

type backend struct {
	http   *storagecore.RemoteHTTP
	drive  string
	folder string
}

// root addresses either the drive root or the selected folder ID.
func (d *backend) root() string {
	if d.folder == "" {
		return d.drive + "/root"
	}
	return d.itemPath(d.folder)
}

// itemPath targets an exact Graph item within the configured drive.
func (d *backend) itemPath(id string) string { return d.drive + "/items/" + url.PathEscape(id) }

// resource builds Graph's path syntax with independently escaped components.
func (d *backend) resource(name string) string {
	if name == "" || name == "." {
		return d.root()
	}
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return d.root() + ":/" + strings.Join(parts, "/")
}

// resolve reads Graph metadata and rejects cross-drive shortcuts.
func (d *backend) resolve(ctx context.Context, name string) (item, error) {
	var result item
	if err := d.json(ctx, http.MethodGet, d.http.URL(d.resource(name)), nil, &result, nil); err != nil {
		return item{}, err
	}
	if result.ID == "" {
		return item{}, fmt.Errorf("storage: OneDrive response omitted item ID")
	}
	if result.Remote != nil || (result.File == nil && result.Folder == nil) {
		return item{}, storagecore.ErrUnsupported
	}
	return result, nil
}

// Stat reads the file size and directory facet from Graph.
func (d *backend) Stat(ctx context.Context, name string) (storagecore.Entry, error) {
	entry, err := d.resolve(ctx, name)
	return storagecore.Entry{IsDir: entry.Folder != nil, Size: entry.Size}, err
}

// List follows same-origin continuation links for one directory.
func (d *backend) List(ctx context.Context, name string) ([]storagecore.Entry, error) {
	parent, err := d.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	if parent.Folder == nil {
		return nil, storagecore.ErrForbidden
	}
	target := d.http.URL(d.itemPath(parent.ID) + "/children")
	var entries []storagecore.Entry
	seen := make(map[string]bool)
	for target != "" {
		if seen[target] {
			return nil, fmt.Errorf("storage: repeated OneDrive continuation URL")
		}
		seen[target] = true
		var result struct {
			Next  string `json:"@odata.nextLink"`
			Items []item `json:"value"`
		}
		if err := d.json(ctx, http.MethodGet, target, nil, &result, nil); err != nil {
			return nil, err
		}
		for _, child := range result.Items {
			if child.Remote == nil && (child.File != nil || child.Folder != nil) {
				entries = append(entries, storagecore.Entry{Path: child.Name, Size: child.Size, IsDir: child.Folder != nil})
			}
		}
		target = result.Next
	}
	return entries, nil
}

// Get follows Graph's download redirect without forwarding authorization to the download host.
func (d *backend) Get(ctx context.Context, name string) ([]byte, error) {
	file, err := d.resolve(ctx, name)
	if err != nil {
		return nil, err
	}
	resp, err := d.download(ctx, file)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// download opens the resolved item ID so a renamed path cannot select a different file.
func (d *backend) download(ctx context.Context, file item) (*http.Response, error) {
	if file.File == nil {
		return nil, storagecore.ErrForbidden
	}
	return d.http.Request(ctx, http.MethodGet, d.http.URL(d.itemPath(file.ID)+"/content"), nil, nil)
}

// Put uploads or replaces an ordinary file using Graph's content API.
func (d *backend) Put(ctx context.Context, name string, data []byte) error {
	if len(data) > maxFileSize {
		return fmt.Errorf("%w: OneDrive single-request uploads are limited to 250 MB", storagecore.ErrUnsupported)
	}
	target := d.resource(name) + ":/content"
	file, err := d.resolve(ctx, name)
	headers := conditions(file)
	headers.Set("Content-Type", "application/octet-stream")
	if err == nil {
		if file.File == nil {
			return storagecore.ErrForbidden
		}
		target = d.itemPath(file.ID) + "/content"
	} else if errors.Is(err, storagecore.ErrNotFound) {
		headers.Set("If-None-Match", "*")
		target += "?%40microsoft.graph.conflictBehavior=fail"
	} else {
		return err
	}
	resp, err := d.http.Request(ctx, http.MethodPut, d.http.URL(target), bytes.NewReader(data), headers)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var saved item
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil {
		return err
	}
	if saved.ID == "" || (file.ID == "" && saved.Name != path.Base(name)) || (file.ID != "" && saved.ID != file.ID) {
		return fmt.Errorf("%w: Graph returned a different upload destination", storagecore.ErrConflict)
	}
	return nil
}

// MakeDir creates a folder without renaming or replacing an existing item.
func (d *backend) MakeDir(ctx context.Context, name string) error {
	parent, err := d.resolve(ctx, path.Dir(name))
	if err != nil {
		return err
	}
	if parent.Folder == nil {
		return storagecore.ErrForbidden
	}
	return d.json(ctx, http.MethodPost, d.http.URL(d.itemPath(parent.ID)+"/children"), map[string]any{
		"name": path.Base(name), "folder": struct{}{}, "@microsoft.graph.conflictBehavior": "fail",
	}, nil, nil)
}

// Delete uses a file ID and any ETag and refuses recursive folder deletion.
func (d *backend) Delete(ctx context.Context, name string) error {
	file, err := d.resolve(ctx, name)
	if err != nil {
		return err
	}
	if file.File == nil {
		return storagecore.ErrUnsupported
	}
	return d.json(ctx, http.MethodDelete, d.http.URL(d.itemPath(file.ID)), nil, nil, conditions(file))
}

// Copy reads and uploads within the single-request limit.
func (d *backend) Copy(ctx context.Context, src, dst string) error {
	file, err := d.resolve(ctx, src)
	if err != nil {
		return err
	}
	if file.Size > maxFileSize {
		return fmt.Errorf("%w: OneDrive copy is limited to 250 MB", storagecore.ErrUnsupported)
	}
	if file.Size < 0 {
		return fmt.Errorf("%w: Graph returned an invalid source size", storagecore.ErrConflict)
	}
	resp, err := d.download(ctx, file)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, file.Size+1))
	if err != nil {
		return err
	}
	if int64(len(data)) != file.Size {
		return fmt.Errorf("%w: Graph source size changed during copy", storagecore.ErrConflict)
	}
	return d.Put(ctx, dst, data)
}

// Move changes the item's name and parent within the configured drive.
func (d *backend) Move(ctx context.Context, src, dst string) error {
	file, err := d.resolve(ctx, src)
	if err != nil {
		return err
	}
	parent, err := d.resolve(ctx, path.Dir(dst))
	if err != nil {
		return err
	}
	if parent.Folder == nil {
		return storagecore.ErrForbidden
	}
	return d.json(ctx, http.MethodPatch, d.http.URL(d.itemPath(file.ID)),
		map[string]any{"name": path.Base(dst), "parentReference": map[string]string{"id": parent.ID}},
		nil, conditions(file))
}

// conditions pins an update to the item revision if Graph returned one.
func conditions(file item) http.Header {
	headers := make(http.Header)
	if file.ETag != "" {
		headers.Set("If-Match", file.ETag)
	}
	return headers
}

// json sends and receives Graph metadata while owning the response body.
func (d *backend) json(ctx context.Context, method, target string, input, output any, headers http.Header) error {
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = bytes.NewReader(payload)
		if headers == nil {
			headers = make(http.Header)
		}
		headers.Set("Content-Type", "application/json")
	}
	resp, err := d.http.Request(ctx, method, target, body, headers)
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
