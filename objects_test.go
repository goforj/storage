package storage

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/goforj/storage/storagecore"
)

// streamFixture exposes the optional capability without adding it to the base Storage interface.
type streamFixture struct{ stubFS }

// WalkObjects keeps the fixture focused on capability discovery.
func (*streamFixture) WalkObjects(context.Context, string, func(storagecore.ObjectInfo) error) error {
	return nil
}

// OpenObject keeps the fixture focused on capability discovery.
func (*streamFixture) OpenObject(context.Context, string, storagecore.OpenObjectOptions) (*storagecore.ObjectReader, error) {
	return nil, nil
}

// PutObject keeps the fixture focused on capability discovery.
func (*streamFixture) PutObject(context.Context, string, io.Reader, storagecore.PutObjectOptions) (storagecore.ObjectInfo, error) {
	return storagecore.ObjectInfo{}, nil
}

// forwardingFixture models a decorator that exposes discovery without claiming to implement streaming.
type forwardingFixture struct{ Storage }

// Objects returns streaming operations only when its wrapped disk supports them.
func (s forwardingFixture) Objects() (storagecore.ObjectStorage, error) {
	return Objects(s.Storage)
}

// TestObjectsCapabilityPreservesExistingStorage verifies supported and unsupported disks and decorators.
func TestObjectsCapabilityPreservesExistingStorage(t *testing.T) {
	stream := &streamFixture{}
	for _, disk := range []Storage{stream, forwardingFixture{Storage: stream}} {
		got, err := Objects(disk)
		if err != nil || got != stream {
			t.Fatal("streaming capability lost", got, err)
		}
	}
	for _, disk := range []Storage{nil, &stubFS{}, forwardingFixture{Storage: &stubFS{}}} {
		if _, err := Objects(disk); !errors.Is(err, ErrUnsupported) {
			t.Fatal(err)
		}
	}
	if got, err := storagecore.Objects(stream); got != stream || err != nil {
		t.Fatal("direct driver capability lost", got, err)
	}
}
