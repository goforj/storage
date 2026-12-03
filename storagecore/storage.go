package storagecore

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
)

// Storage defines the synchronous object and directory operations implemented by every driver.
type Storage interface {
	// Close releases driver-owned resources. It returns nil when there is nothing to release.
	Close() error
	Get(ctx context.Context, p string) ([]byte, error)
	Put(ctx context.Context, p string, contents []byte) error
	MakeDir(ctx context.Context, p string) error
	Delete(ctx context.Context, p string) error
	Stat(ctx context.Context, p string) (Entry, error)
	Exists(ctx context.Context, p string) (bool, error)
	List(ctx context.Context, p string) ([]Entry, error)
	Walk(ctx context.Context, p string, fn func(Entry) error) error
	Copy(ctx context.Context, src, dst string) error
	Move(ctx context.Context, src, dst string) error
	URL(ctx context.Context, p string) (string, error)
}

// ListPageResult contains one deterministic window from a directory listing.
type ListPageResult struct {
	Entries []Entry
	Offset  int
	Limit   int
	HasMore bool
}

// PagedStorage is implemented by drivers that expose synchronous listing windows.
type PagedStorage interface {
	ListPage(ctx context.Context, p string, offset, limit int) (ListPageResult, error)
}

// CursorPage holds immediate children from one backend page. An empty NextCursor
// marks the end, even when a backend returns an empty page earlier.
type CursorPage struct {
	Entries    []Entry
	NextCursor string
}

// CursorStorage exposes one-level listing with a backend continuation cursor.
type CursorStorage interface {
	// ListCursorPage starts with an empty cursor. Pass each NextCursor back for
	// the same disk and path. Limit is a positive upper bound on entries and
	// may be constrained by the driver. Ordering across pages follows the backend.
	ListCursorPage(ctx context.Context, path, cursor string, limit int) (CursorPage, error)
}

// normalizeContext keeps context methods nil-safe without changing the public compatibility surface.
func normalizeContext(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// Entry describes a logical object or directory without exposing backend-specific metadata.
type Entry struct {
	Path  string
	Size  int64
	IsDir bool
}

var (
	// ErrNotFound reports that a requested logical object or directory does not exist.
	ErrNotFound = errors.New("storage: not found")
	// ErrConflict reports that an entry changed during an operation.
	ErrConflict = errors.New("storage: conflict")
	// ErrForbidden reports an invalid operation or a backend permission denial.
	ErrForbidden = errors.New("storage: forbidden")
	// ErrUnsupported reports an operation that a backend cannot safely provide.
	ErrUnsupported = errors.New("storage: unsupported operation")
)

// DiskName identifies a configured disk in manager lookups.
type DiskName string

// ResolvedConfig carries the compatibility fields used by registry-based construction.
// Driver-specific configuration belongs in the corresponding driver's typed Config.
type ResolvedConfig struct {
	Driver string

	Remote           string
	Prefix           string
	RcloneConfigPath string
	RcloneConfigData string

	// LocalBufferedWrites lets the OS flush local writes asynchronously.
	LocalBufferedWrites bool

	S3Bucket          string
	S3Endpoint        string
	S3Region          string
	S3AccessKeyID     string
	S3SecretAccessKey string
	S3UsePathStyle    bool
	S3UnsignedPayload bool

	SFTPHost                  string
	SFTPPort                  int
	SFTPUser                  string
	SFTPPassword              string
	SFTPKeyPath               string
	SFTPKnownHostsPath        string
	SFTPInsecureIgnoreHostKey bool

	FTPHost               string
	FTPPort               int
	FTPUser               string
	FTPPassword           string
	FTPStagedWrites       bool
	FTPTLS                bool
	FTPInsecureSkipVerify bool

	DropboxToken string

	GCSBucket          string
	GCSCredentialsJSON string
	GCSEndpoint        string

	AzureBlobAccountURL       string
	AzureBlobContainer        string
	AzureBlobConnectionString string

	SMBAddress  string
	SMBShare    string
	SMBUser     string
	SMBPassword string
	SMBDomain   string

	RedisAddr     string
	RedisUsername string
	RedisPassword string
	RedisDB       int

	GoogleDriveFolderID string
	GoogleSharedDriveID string
	OneDriveID          string
	OneDriveFolderID    string
	WebDAVUser          string
	WebDAVPassword      string
	RemoteEndpoint      string
	RemoteAccessToken   *RemoteTokenSource
}

// NormalizePath converts separators and rejects paths that cannot be represented portably.
func NormalizePath(p string) (string, error) {
	cleanedInput := strings.TrimSpace(p)
	if strings.ContainsRune(cleanedInput, '\x00') {
		return "", fmt.Errorf("%w: invalid path", ErrForbidden)
	}
	cleanedInput = strings.ReplaceAll(cleanedInput, "\\", "/")
	cleaned := path.Clean(cleanedInput)
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "." {
		cleaned = ""
	}
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: invalid path", ErrForbidden)
	}
	return cleaned, nil
}

// ValidateEntryPath rejects backend names that would resolve to a different entry.
func ValidateEntryPath(p string) error {
	normalized, err := NormalizePath(p)
	if err != nil || normalized != p {
		return fmt.Errorf("%w: backend path %q is not a portable storage path", ErrUnsupported, p)
	}
	return nil
}

// JoinPrefix combines an already-normalized backend prefix with a logical path.
func JoinPrefix(prefix, p string) string {
	if prefix == "" {
		return p
	}
	if p == "" {
		return prefix
	}
	return path.Join(prefix, p)
}

// PaginateEntries clamps caller-provided bounds so even extreme values cannot panic.
func PaginateEntries(entries []Entry, offset, limit int) ListPageResult {
	if offset < 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 100
	}
	if offset > len(entries) {
		offset = len(entries)
	}
	pageSize := limit
	remaining := len(entries) - offset
	if pageSize > remaining {
		pageSize = remaining
	}
	end := offset + pageSize
	pageEntries := make([]Entry, end-offset)
	copy(pageEntries, entries[offset:end])
	return ListPageResult{
		Entries: pageEntries,
		Offset:  offset,
		Limit:   limit,
		HasMore: end < len(entries),
	}
}
