// Package webdavstorage connects Storage to WebDAV collection servers.
package webdavstorage

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/goforj/storage/storagecore"
)

// Config selects a WebDAV collection and optional basic authentication credentials.
// Use the full collection endpoint, such as a Nextcloud user's files URL.
//
// Copy and move require an unused destination. File deletion requires a strong ETag and a server that honors If-Match. Support for other operations depends on the server.
// @group Driver Config
//
// Example: configure WebDAV
//
//	cfg := webdavstorage.Config{Endpoint: "https://files.example.com/remote.php/dav/files/backups/", User: "backups", Password: os.Getenv("WEBDAV_PASSWORD")}
//	_ = cfg
type Config struct {
	Endpoint string
	User     string
	Password string
}

// DriverName identifies the WebDAV driver.
// @group Driver Config
//
// Example: identify the registered driver
//
//	fmt.Println((webdavstorage.Config{}).DriverName())
//	// Output: webdav
func (Config) DriverName() string { return "webdav" }

// ResolvedConfig carries WebDAV settings to registry-based construction.
// @group Driver Config
//
// Example: inspect the resolved driver name
//
//	fmt.Println((webdavstorage.Config{}).ResolvedConfig().Driver)
//	// Output: webdav
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{Driver: c.DriverName(), RemoteEndpoint: c.Endpoint, WebDAVUser: c.User, WebDAVPassword: c.Password}
}

// init registers the WebDAV factory.
func init() { storagecore.RegisterDriver((Config{}).DriverName(), open) }

// New prepares a WebDAV disk at an existing collection URL.
// @group Driver Constructors
//
// Example: initialize WebDAV
//
//	cfg := webdavstorage.Config{Endpoint: "https://files.example.com/remote.php/dav/files/backups/", User: "backups", Password: os.Getenv("WEBDAV_PASSWORD")}
//	disk, err := webdavstorage.New(cfg)
//	if err != nil {
//		log.Fatal(err)
//	}
//	_ = disk
func New(cfg Config) (storagecore.Storage, error) {
	return open(context.Background(), cfg.ResolvedConfig())
}

// open prepares the HTTP transport without contacting the server.
func open(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cfg.WebDAVUser == "" && cfg.WebDAVPassword != "" {
		return nil, fmt.Errorf("%w: WebDAV password requires a username", storagecore.ErrForbidden)
	}
	client, err := storagecore.NewRemoteHTTP(cfg.RemoteEndpoint, func(req *http.Request) error {
		if cfg.WebDAVUser != "" {
			req.SetBasicAuth(cfg.WebDAVUser, cfg.WebDAVPassword)
		}
		return nil
	}, false)
	if err != nil {
		return nil, err
	}
	return storagecore.NewRemotePathStorage(&backend{http: client}, true), nil
}

type backend struct {
	http *storagecore.RemoteHTTP
}

type multistatus struct {
	XMLName   xml.Name      `xml:"DAV: multistatus"`
	Responses []davResponse `xml:"DAV: response"`
}

type davResponse struct {
	Href      string     `xml:"DAV: href"`
	Status    string     `xml:"DAV: status"`
	PropStats []propStat `xml:"DAV: propstat"`
}

type propStat struct {
	Status string `xml:"DAV: status"`
	Props  struct {
		ResourceType *struct {
			Collection *struct{} `xml:"DAV: collection"`
		} `xml:"DAV: resourcetype"`
		Size *int64  `xml:"DAV: getcontentlength"`
		ETag *string `xml:"DAV: getetag"`
	} `xml:"DAV: prop"`
}

const properties = `<?xml version="1.0"?><propfind xmlns="DAV:"><prop><resourcetype/><getcontentlength/><getetag/></prop></propfind>`

// resource escapes each path component without double-encoding separators.
func (d *backend) resource(name string) string {
	parts := strings.Split(name, "/")
	for i := range parts {
		parts[i] = url.PathEscape(parts[i])
	}
	return d.http.URL(strings.Join(parts, "/"))
}

// entry resolves a PROPFIND result and any strong revision supplied by the server.
func (row davResponse) entry() (storagecore.Entry, string, error) {
	if statusCode(row.Status) >= 400 {
		return storagecore.Entry{}, "", fmt.Errorf("storage: WebDAV child returned HTTP %d", statusCode(row.Status))
	}
	var entry storagecore.Entry
	var etag string
	foundType := false
	for _, candidate := range row.PropStats {
		if code := statusCode(candidate.Status); code < 200 || code >= 300 {
			continue
		}
		if candidate.Props.ResourceType != nil {
			isDir := candidate.Props.ResourceType.Collection != nil
			if foundType && entry.IsDir != isDir {
				return storagecore.Entry{}, "", fmt.Errorf("%w: WebDAV response returned conflicting resource types", storagecore.ErrUnsupported)
			}
			entry.IsDir = isDir
			foundType = true
		}
		if candidate.Props.Size != nil {
			entry.Size = *candidate.Props.Size
		}
		if candidate.Props.ETag != nil {
			etag = *candidate.Props.ETag
		}
	}
	if !foundType {
		return storagecore.Entry{}, "", fmt.Errorf("%w: WebDAV response omitted a successful resource type", storagecore.ErrUnsupported)
	}
	return entry, etag, nil
}

// statusCode parses the HTTP status line carried by a multistatus response.
func statusCode(line string) int {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return 0
	}
	code, _ := strconv.Atoi(fields[1])
	return code
}

// find decodes the bounded multistatus returned by PROPFIND.
func (d *backend) find(ctx context.Context, name, depth string) (*url.URL, []davResponse, error) {
	target, err := url.Parse(d.resource(name))
	if err != nil {
		return nil, nil, err
	}
	resp, err := d.http.Request(ctx, "PROPFIND", target.String(), strings.NewReader(properties), http.Header{
		"Depth": {depth}, "Content-Type": {"application/xml"},
	})
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus {
		return nil, nil, fmt.Errorf("%w: WebDAV PROPFIND requires multistatus", storagecore.ErrUnsupported)
	}
	var body multistatus
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&body); err != nil {
		return nil, nil, err
	}
	return target, body.Responses, nil
}

// relative confines returned hrefs to the requested URI and preserves the spelling of each child.
func relative(target *url.URL, href string) (string, error) {
	ref, err := url.Parse(href)
	if err != nil || href == "" {
		return "", fmt.Errorf("%w: invalid WebDAV href", storagecore.ErrUnsupported)
	}
	parent := *target
	parent.Path = strings.TrimRight(parent.Path, "/") + "/"
	parent.RawPath = ""
	child := parent.ResolveReference(ref)
	if child.User != nil || child.Scheme != target.Scheme || !strings.EqualFold(child.Host, target.Host) {
		return "", fmt.Errorf("%w: WebDAV returned a foreign href", storagecore.ErrUnsupported)
	}
	root := strings.TrimRight(target.Path, "/")
	actual := strings.TrimRight(child.Path, "/")
	if actual == root {
		return "", nil
	}
	rel, ok := strings.CutPrefix(actual, root+"/")
	if !ok || rel == "" || strings.Contains(rel, "/") {
		return "", fmt.Errorf("%w: WebDAV href is outside the requested directory", storagecore.ErrUnsupported)
	}
	return rel, nil
}

// propertiesOf selects the response for the requested resource.
func (d *backend) propertiesOf(ctx context.Context, name string) (storagecore.Entry, string, error) {
	target, rows, err := d.find(ctx, name, "0")
	if err != nil {
		return storagecore.Entry{}, "", err
	}
	for _, row := range rows {
		rel, err := relative(target, row.Href)
		if err != nil {
			return storagecore.Entry{}, "", err
		}
		if rel == "" {
			return row.entry()
		}
	}
	return storagecore.Entry{}, "", storagecore.ErrNotFound
}

// Stat reads metadata for a single resource.
func (d *backend) Stat(ctx context.Context, name string) (storagecore.Entry, error) {
	entry, _, err := d.propertiesOf(ctx, name)
	return entry, err
}

// List reads one collection level and verifies that the requested resource is a directory.
func (d *backend) List(ctx context.Context, name string) ([]storagecore.Entry, error) {
	target, rows, err := d.find(ctx, name, "1")
	if err != nil {
		return nil, err
	}
	entries := make([]storagecore.Entry, 0, len(rows))
	found := false
	for _, row := range rows {
		rel, err := relative(target, row.Href)
		if err != nil {
			return nil, err
		}
		entry, _, err := row.entry()
		if err != nil {
			return nil, err
		}
		if rel == "" {
			if !entry.IsDir {
				return nil, fmt.Errorf("%w: WebDAV path is not a collection", storagecore.ErrForbidden)
			}
			found = true
			continue
		}
		entry.Path = rel
		entries = append(entries, entry)
	}
	if !found {
		return nil, storagecore.ErrNotFound
	}
	return entries, nil
}

// Get downloads the resource into the caller's byte slice.
func (d *backend) Get(ctx context.Context, name string) ([]byte, error) {
	resp, err := d.http.Request(ctx, http.MethodGet, d.resource(name), nil, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return io.ReadAll(resp.Body)
}

// Put replaces a file through WebDAV PUT.
func (d *backend) Put(ctx context.Context, name string, data []byte) error {
	return d.mutate(ctx, http.MethodPut, name, bytes.NewReader(data), http.Header{"Content-Type": {"application/octet-stream"}})
}

// MakeDir creates one collection beneath an existing parent.
func (d *backend) MakeDir(ctx context.Context, name string) error {
	err := d.mutate(ctx, "MKCOL", name, nil, nil)
	if errors.Is(err, storagecore.ErrUnsupported) {
		if entry, statErr := d.Stat(ctx, name); statErr == nil && entry.IsDir {
			return nil
		}
	}
	return err
}

// Delete requires a strong revision so a substituted collection cannot be removed recursively.
func (d *backend) Delete(ctx context.Context, name string) error {
	entry, etag, err := d.propertiesOf(ctx, name)
	if err != nil {
		return err
	}
	// WebDAV DELETE on a collection is recursive, including concurrent children.
	if entry.IsDir {
		return storagecore.ErrUnsupported
	}
	if !strongETag(etag) {
		return fmt.Errorf("%w: WebDAV file deletion requires a strong ETag", storagecore.ErrUnsupported)
	}
	return d.mutate(ctx, http.MethodDelete, name, nil, http.Header{"If-Match": {etag}})
}

// strongETag accepts one quoted entity tag, excluding weak tags and wildcard conditions.
func strongETag(etag string) bool {
	if len(etag) < 2 || etag[0] != '"' || etag[len(etag)-1] != '"' {
		return false
	}
	for i := 1; i < len(etag)-1; i++ {
		if etag[i] < 0x21 || etag[i] == '"' || etag[i] == 0x7f {
			return false
		}
	}
	return true
}

// Copy asks the server to copy one file without replacing a destination collection.
func (d *backend) Copy(ctx context.Context, src, dst string) error {
	return d.mutate(ctx, "COPY", src, nil, http.Header{"Destination": {d.resource(dst)}, "Depth": {"0"}, "Overwrite": {"F"}})
}

// Move uses a WebDAV MOVE without overwriting the destination.
func (d *backend) Move(ctx context.Context, src, dst string) error {
	return d.mutate(ctx, "MOVE", src, nil, http.Header{"Destination": {d.resource(dst)}, "Overwrite": {"F"}})
}

// mutate rejects a partial multistatus result rather than reporting a completed mutation.
func (d *backend) mutate(ctx context.Context, method, name string, data io.Reader, headers http.Header) error {
	resp, err := d.http.Request(ctx, method, d.resource(name), data, headers)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusMultiStatus {
		return fmt.Errorf("%w: WebDAV %s returned a partial result for %q", storagecore.ErrConflict, method, path.Base(name))
	}
	return nil
}
