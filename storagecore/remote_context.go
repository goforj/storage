package storagecore

import (
	"context"
)

// Get uses the default operation context.
func (d *RemotePathStorage) Get(p string) ([]byte, error) {
	return d.GetContext(context.Background(), p)
}

// Put uses the default operation context.
func (d *RemotePathStorage) Put(p string, contents []byte) error {
	return d.PutContext(context.Background(), p, contents)
}

// MakeDir uses the default operation context.
func (d *RemotePathStorage) MakeDir(p string) error {
	return d.MakeDirContext(context.Background(), p)
}

// Delete uses the default operation context.
func (d *RemotePathStorage) Delete(p string) error {
	return d.DeleteContext(context.Background(), p)
}

// Stat uses the default operation context.
func (d *RemotePathStorage) Stat(p string) (Entry, error) {
	return d.StatContext(context.Background(), p)
}

// Exists uses the default operation context.
func (d *RemotePathStorage) Exists(p string) (bool, error) {
	return d.ExistsContext(context.Background(), p)
}

// List uses the default operation context.
func (d *RemotePathStorage) List(p string) ([]Entry, error) {
	return d.ListContext(context.Background(), p)
}

// ListPage uses the default operation context.
func (d *RemotePathStorage) ListPage(p string, offset, limit int) (ListPageResult, error) {
	return d.ListPageContext(context.Background(), p, offset, limit)
}

// Walk uses the default operation context.
func (d *RemotePathStorage) Walk(p string, fn func(Entry) error) error {
	return d.WalkContext(context.Background(), p, fn)
}

// Copy uses the default operation context.
func (d *RemotePathStorage) Copy(src, dst string) error {
	return d.CopyContext(context.Background(), src, dst)
}

// Move uses the default operation context.
func (d *RemotePathStorage) Move(src, dst string) error {
	return d.MoveContext(context.Background(), src, dst)
}

// URL uses the default operation context.
func (d *RemotePathStorage) URL(p string) (string, error) {
	return d.URLContext(context.Background(), p)
}
