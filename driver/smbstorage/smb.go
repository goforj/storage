// Package smbstorage connects Storage to SMB 2 and SMB 3 file shares.
package smbstorage

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cloudsoda/go-smb2"
	"github.com/goforj/storage/storagecore"
)

var (
	_ storagecore.Storage             = (*driver)(nil)
	_ storagecore.ContextStorage      = (*driver)(nil)
	_ storagecore.ContextPagedStorage = (*driver)(nil)
	_ io.Closer                       = (*driver)(nil)
)

// Config defines an authenticated SMB disk rooted at a share.
//
// The driver uses NTLM credentials over SMB 2 or 3 and requires signing. Set permissions on the share and filesystem. Enforce encryption on the server if your network requires it.
// @group Driver Config
//
// Example: configure the disk
//
//	cfg := smbstorage.Config{
//		Address:  "fileserver.example.com",
//		Share:    "backups",
//		User:     "storage",
//		Password: os.Getenv("SMB_PASSWORD"),
//		Domain:   "EXAMPLE",
//		Prefix:   "nightly",
//	}
//	_ = cfg
type Config struct {
	Address  string
	Share    string
	User     string
	Password string
	Domain   string
	Prefix   string
}

// DriverName identifies the SMB driver in the registry.
// @group Driver Config
//
// Example: identify the driver
//
//	fmt.Println((smbstorage.Config{}).DriverName())
//	// Output: smb
func (Config) DriverName() string { return "smb" }

// ResolvedConfig carries SMB settings to registry-based construction.
// @group Driver Config
//
// Example: inspect the disk prefix
//
//	cfg := smbstorage.Config{Prefix: "backups"}
//	fmt.Println(cfg.ResolvedConfig().Prefix)
//	// Output: backups
func (c Config) ResolvedConfig() storagecore.ResolvedConfig {
	return storagecore.ResolvedConfig{
		Driver: c.DriverName(), Prefix: c.Prefix,
		SMBAddress: c.Address, SMBShare: c.Share, SMBUser: c.User,
		SMBPassword: c.Password, SMBDomain: c.Domain,
	}
}

type driver struct {
	share    *smb2.Share
	session  *smb2.Session
	prefix   string
	close    sync.Once
	closeErr error
}

// init registers the driver for typed construction.
func init() { storagecore.RegisterDriver((Config{}).DriverName(), open) }

// New opens a signed SMB session. Close the returned disk when it is no longer needed.
// @group Driver Constructors
//
// Example: open a disk
//
//	disk, err := smbstorage.New(smbstorage.Config{
//		Address:  "fileserver.example.com",
//		Share:    "backups",
//		User:     "storage",
//		Password: os.Getenv("SMB_PASSWORD"),
//	})
//	if err != nil {
//		log.Fatal(err)
//	}
//	defer disk.(io.Closer).Close()
func New(cfg Config) (storagecore.Storage, error) {
	return open(context.Background(), cfg.ResolvedConfig())
}

// open authenticates and mounts a single share using the setup context.
func open(ctx context.Context, cfg storagecore.ResolvedConfig) (storagecore.Storage, error) {
	ctx, cancel := context.WithTimeout(normalizeContext(ctx), 15*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	address, host, err := smbAddress(cfg.SMBAddress)
	if err != nil {
		return nil, err
	}
	if cfg.SMBShare == "" || strings.ContainsAny(cfg.SMBShare, "/\\") || validateComponent(cfg.SMBShare) != nil || cfg.SMBUser == "" || cfg.SMBPassword == "" {
		return nil, fmt.Errorf("%w: SMB requires a share, username, and password", storagecore.ErrForbidden)
	}
	prefix, err := logicalPath(cfg.Prefix, true)
	if err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{Timeout: 15 * time.Second}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	client := smb2.Dialer{
		Negotiator: smb2.Negotiator{RequireMessageSigning: true},
		Initiator: &smb2.NTLMInitiator{
			User: cfg.SMBUser, Password: cfg.SMBPassword, Domain: cfg.SMBDomain,
		},
	}
	session, err := client.DialConn(ctx, conn, address)
	if err != nil {
		return nil, errors.Join(wrapError(err), conn.Close())
	}
	share, err := session.WithContext(ctx).Mount(`\\` + host + `\` + cfg.SMBShare)
	if err != nil {
		return nil, errors.Join(wrapError(err), conn.Close())
	}
	disk := &driver{share: share, session: session, prefix: prefix}
	if prefix != "" {
		if err := makeDirs(share.WithContext(ctx), prefix); err != nil {
			return nil, errors.Join(err, disk.Close())
		}
	}
	return disk, nil
}

// smbAddress supports DNS names, IPv4 and IPv6 with the default or an explicit port.
func smbAddress(address string) (string, string, error) {
	host := strings.TrimSpace(address)
	port := "445"
	if strings.Contains(host, ":") && net.ParseIP(host) == nil {
		var err error
		host, port, err = net.SplitHostPort(host)
		if err != nil {
			return "", "", fmt.Errorf("%w: invalid SMB host and port", storagecore.ErrForbidden)
		}
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 || host == "" || strings.ContainsAny(host, "/\\ \t\n\r\x00") {
		return "", "", fmt.Errorf("%w: invalid SMB host and port", storagecore.ErrForbidden)
	}
	return net.JoinHostPort(host, port), host, nil
}

// Close unmounts and logs out once, then releases the underlying TCP connection.
func (d *driver) Close() error {
	d.close.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		d.closeErr = errors.Join(d.share.WithContext(ctx).Umount(), d.session.WithContext(ctx).Logoff())
	})
	return d.closeErr
}

// logicalPath applies the shared path convention and rejects Windows aliases.
func logicalPath(name string, allowRoot bool) (string, error) {
	name, err := storagecore.NormalizePath(name)
	if err != nil {
		return "", err
	}
	if name == "" {
		if allowRoot {
			return "", nil
		}
		return "", fmt.Errorf("%w: SMB operation requires a non-root path", storagecore.ErrForbidden)
	}
	for _, component := range strings.Split(name, "/") {
		if err := validateComponent(component); err != nil {
			return "", err
		}
	}
	return name, nil
}

// validateComponent rejects names that can address alternate streams or Windows devices.
func validateComponent(component string) error {
	if component == "." || component == ".." || strings.ContainsAny(component, "<>:\"|?*") ||
		strings.HasSuffix(component, ".") || strings.HasSuffix(component, " ") ||
		strings.IndexFunc(component, func(r rune) bool { return r < 32 }) >= 0 {
		return fmt.Errorf("%w: invalid SMB path component %q", storagecore.ErrForbidden, component)
	}
	stem, _, _ := strings.Cut(strings.ToUpper(component), ".")
	stem = strings.TrimRight(stem, " ")
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return fmt.Errorf("%w: reserved SMB name %q", storagecore.ErrForbidden, component)
	}
	if len(stem) >= 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) &&
		strings.ContainsAny(stem[3:], "123456789¹²³") && len([]rune(stem[3:])) == 1 {
		return fmt.Errorf("%w: reserved SMB name %q", storagecore.ErrForbidden, component)
	}
	return nil
}

// target projects a logical path inside the configured share and prefix.
func (d *driver) target(ctx context.Context, p string, root bool) (*smb2.Share, string, string, error) {
	ctx = normalizeContext(ctx)
	if err := ctx.Err(); err != nil {
		return nil, "", "", err
	}
	name, err := logicalPath(p, root)
	if err != nil {
		return nil, "", "", err
	}
	return d.share.WithContext(ctx), storagecore.JoinPrefix(d.prefix, name), name, nil
}

// inspect rejects visible symlinks and special entries along a path.
func inspect(share *smb2.Share, name string) (fs.FileInfo, error) {
	if name == "" || name == "." {
		return share.Lstat("")
	}
	if parent := path.Dir(name); parent != "." {
		if _, err := inspect(share, parent); err != nil {
			return nil, err
		}
	}
	info, err := share.Lstat(name)
	if err != nil {
		return nil, wrapError(err)
	}
	if info.Mode()&fs.ModeSymlink != 0 || (!info.IsDir() && !info.Mode().IsRegular()) {
		return nil, fmt.Errorf("%w: SMB special entry %q", storagecore.ErrForbidden, name)
	}
	return info, nil
}

// makeDirs creates only missing parents and rejects visible symlinks.
func makeDirs(share *smb2.Share, name string) error {
	if name == "." || name == "" {
		return nil
	}
	if err := makeDirs(share, path.Dir(name)); err != nil {
		return err
	}
	info, err := share.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		if err := share.Mkdir(name, 0o755); err == nil || !errors.Is(err, fs.ErrExist) {
			return wrapError(err)
		}
		info, err = share.Lstat(name)
	}
	if err != nil {
		return wrapError(err)
	}
	if !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%w: SMB parent %q is not a directory", storagecore.ErrForbidden, name)
	}
	return nil
}

// GetContext reads a complete file through the mounted share.
func (d *driver) GetContext(ctx context.Context, p string) ([]byte, error) {
	share, name, _, err := d.target(ctx, p, false)
	if err != nil {
		return nil, err
	}
	if err := requireFile(share, name); err != nil {
		return nil, err
	}
	f, err := share.Open(name)
	if err != nil {
		return nil, wrapError(err)
	}
	data, err := io.ReadAll(f)
	return data, wrapError(errors.Join(err, f.Close()))
}

// PutContext stages writes in the destination directory before replacing a file.
func (d *driver) PutContext(ctx context.Context, p string, contents []byte) error {
	share, name, _, err := d.target(ctx, p, false)
	if err != nil {
		return err
	}
	return d.stage(normalizeContext(ctx), share, name, bytes.NewReader(contents))
}

// stage closes a complete temporary file before making it visible at the destination.
func (d *driver) stage(ctx context.Context, share *smb2.Share, name string, body io.Reader) (err error) {
	if err := makeDirs(share, path.Dir(name)); err != nil {
		return err
	}
	temporary := path.Join(path.Dir(name), ".storage-tmp-"+rand.Text())
	f, err := share.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return wrapError(err)
	}
	defer func() {
		if err != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			removeErr := d.share.WithContext(cleanup).Remove(temporary)
			if !errors.Is(removeErr, fs.ErrNotExist) {
				err = errors.Join(err, wrapError(removeErr))
			}
		}
	}()
	// The SMB library's File-to-File fast path requires server copy permissions.
	// Open both handles with only the permissions needed for an ordinary transfer.
	_, copyErr := io.Copy(struct{ io.Writer }{f}, struct{ io.Reader }{body})
	if err := errors.Join(copyErr, f.Close(), ctx.Err()); err != nil {
		return wrapError(err)
	}
	return wrapError(share.Rename(temporary, name))
}

// MakeDirContext creates the directory and any missing parents.
func (d *driver) MakeDirContext(ctx context.Context, p string) error {
	share, name, _, err := d.target(ctx, p, true)
	if err != nil {
		return err
	}
	return makeDirs(share, name)
}

// DeleteContext removes a file or an empty directory with one server operation.
func (d *driver) DeleteContext(ctx context.Context, p string) error {
	share, name, _, err := d.target(ctx, p, false)
	if err != nil {
		return err
	}
	if _, err := inspect(share, name); err != nil {
		return err
	}
	return wrapError(share.Remove(name))
}

// StatContext returns file size or identifies a logical directory.
func (d *driver) StatContext(ctx context.Context, p string) (storagecore.Entry, error) {
	share, name, logical, err := d.target(ctx, p, true)
	if err != nil {
		return storagecore.Entry{}, err
	}
	if logical == "" {
		return storagecore.Entry{IsDir: true}, nil
	}
	info, err := inspect(share, name)
	if err != nil {
		return storagecore.Entry{}, err
	}
	return entry(logical, info), nil
}

// entry converts SMB metadata into portable Storage metadata.
func entry(name string, info fs.FileInfo) storagecore.Entry {
	out := storagecore.Entry{Path: name, IsDir: info.IsDir()}
	if !out.IsDir {
		out.Size = info.Size()
	}
	return out
}

// ExistsContext distinguishes missing entries from permission and transport failures.
func (d *driver) ExistsContext(ctx context.Context, p string) (bool, error) {
	_, err := d.StatContext(ctx, p)
	if errors.Is(err, storagecore.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// ListContext returns the immediate children of a directory in path order.
func (d *driver) ListContext(ctx context.Context, p string) ([]storagecore.Entry, error) {
	share, name, logical, err := d.target(ctx, p, true)
	if err != nil {
		return nil, err
	}
	info, err := inspect(share, name)
	if err != nil {
		return nil, wrapError(err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: SMB path is not a directory", storagecore.ErrForbidden)
	}
	children, err := share.ReadDir(name)
	if err != nil {
		return nil, wrapError(err)
	}
	entries := make([]storagecore.Entry, 0, len(children))
	for _, child := range children {
		leaf := child.Name()
		if err := storagecore.ValidateEntryPath(leaf); err != nil {
			return nil, err
		}
		if strings.Contains(leaf, "/") || validateComponent(leaf) != nil {
			return nil, fmt.Errorf("%w: non-portable SMB entry %q", storagecore.ErrUnsupported, leaf)
		}
		if child.Mode()&fs.ModeSymlink != 0 || (!child.IsDir() && !child.Mode().IsRegular()) {
			continue
		}
		entries = append(entries, entry(storagecore.JoinPrefix(logical, leaf), child))
	}
	slices.SortFunc(entries, func(a, b storagecore.Entry) int { return strings.Compare(a.Path, b.Path) })
	return entries, nil
}

// ListPageContext applies the shared offset pagination to an SMB directory listing.
func (d *driver) ListPageContext(ctx context.Context, p string, offset, limit int) (storagecore.ListPageResult, error) {
	entries, err := d.ListContext(ctx, p)
	if err != nil {
		return storagecore.ListPageResult{}, err
	}
	return storagecore.PaginateEntries(entries, offset, limit), nil
}

// WalkContext visits a file or the descendants of a directory.
func (d *driver) WalkContext(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	root, err := d.StatContext(ctx, p)
	if err != nil {
		return err
	}
	if !root.IsDir {
		return fn(root)
	}
	return d.walkDir(normalizeContext(ctx), root.Path, fn)
}

// walkDir traverses one directory at a time so callbacks can stop further requests.
func (d *driver) walkDir(ctx context.Context, p string, fn func(storagecore.Entry) error) error {
	entries, err := d.ListContext(ctx, p)
	if err != nil {
		return err
	}
	for _, child := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(child); err != nil {
			return err
		}
		if child.IsDir {
			if err := d.walkDir(ctx, child.Path, fn); err != nil {
				return err
			}
		}
	}
	return nil
}

// CopyContext transfers a file with bounded memory and stages its replacement.
func (d *driver) CopyContext(ctx context.Context, src, dst string) error {
	share, source, _, err := d.target(ctx, src, false)
	if err != nil {
		return err
	}
	_, dest, _, err := d.target(ctx, dst, false)
	if err != nil {
		return err
	}
	if err := requireFile(share, source); err != nil {
		return err
	}
	if source == dest {
		return nil
	}
	f, err := share.Open(source)
	if err != nil {
		return wrapError(err)
	}
	return errors.Join(d.stage(normalizeContext(ctx), share, dest, f), wrapError(f.Close()))
}

// requireFile prevents file operations from following visible links or opening directories.
func requireFile(share *smb2.Share, name string) error {
	info, err := inspect(share, name)
	if err != nil {
		return err
	}
	if info.IsDir() {
		return fmt.Errorf("%w: SMB path is a directory", storagecore.ErrForbidden)
	}
	return nil
}

// MoveContext uses the server's same-share rename for files and directories.
func (d *driver) MoveContext(ctx context.Context, src, dst string) error {
	share, source, _, err := d.target(ctx, src, false)
	if err != nil {
		return err
	}
	_, dest, _, err := d.target(ctx, dst, false)
	if err != nil {
		return err
	}
	if strings.HasPrefix(strings.ToLower(dest), strings.ToLower(source)+"/") {
		return fmt.Errorf("%w: SMB destination is inside source", storagecore.ErrForbidden)
	}
	if _, err := inspect(share, source); err != nil {
		return err
	}
	if source == dest {
		return nil
	}
	if err := makeDirs(share, path.Dir(dest)); err != nil {
		return err
	}
	return wrapError(share.Rename(source, dest))
}

// URLContext reports that an SMB share has no HTTP access URL.
func (d *driver) URLContext(ctx context.Context, p string) (string, error) {
	if _, _, _, err := d.target(ctx, p, false); err != nil {
		return "", err
	}
	return "", storagecore.ErrUnsupported
}

// wrapError maps portable filesystem errors without discarding server errors.
func wrapError(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: %w", storagecore.ErrNotFound, err)
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%w: %w", storagecore.ErrForbidden, err)
	default:
		return err
	}
}
