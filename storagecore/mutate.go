package storagecore

import "context"

// EntryMutator changes the file or directory identified by an Entry's Path and IsDir fields.
type EntryMutator interface {
	DeleteEntry(ctx context.Context, entry Entry) error
	MoveEntry(ctx context.Context, entry Entry, dst string) error
}
