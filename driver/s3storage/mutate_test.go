package s3storage

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/goforj/storage/storagecore"
)

// TestEntryMutationValidation rejects invalid or canceled operations before requesting S3.
func TestEntryMutationValidation(t *testing.T) {
	disk := &driver{}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	for _, test := range []struct {
		call func() error
		want error
	}{
		{func() error { return disk.DeleteEntry(ctx, storagecore.Entry{Path: "report"}) }, context.Canceled},
		{func() error { return disk.MoveEntry(ctx, storagecore.Entry{Path: "report"}, "archive") }, context.Canceled},
		{func() error { return disk.DeleteEntry(t.Context(), storagecore.Entry{Path: "../outside"}) }, storagecore.ErrForbidden},
		{func() error { return disk.MoveEntry(t.Context(), storagecore.Entry{Path: "../outside"}, "archive") }, storagecore.ErrForbidden},
		{func() error { return disk.MoveEntry(t.Context(), storagecore.Entry{Path: "report"}, "../outside") }, storagecore.ErrForbidden},
		{func() error { return disk.MoveEntry(t.Context(), storagecore.Entry{Path: "report"}, "") }, storagecore.ErrForbidden},
	} {
		if err := test.call(); !errors.Is(err, test.want) {
			t.Errorf("mutation returned %v, want %v", err, test.want)
		}
	}
}

// TestMoveEntryKeepsSourceIfNoCopyOccurs verifies that a same-path move or failed copy never deletes the source.
func TestMoveEntryKeepsSourceIfNoCopyOccurs(t *testing.T) {
	copyErr := errors.New("copy failed")
	client := &fakeS3{headOK: true, copyErr: copyErr}
	disk := &driver{client: client, bucket: "bucket"}
	entry := storagecore.Entry{Path: "report"}
	if err := disk.MoveEntry(t.Context(), entry, "./report"); err != nil {
		t.Fatal(err)
	}
	if err := disk.MoveEntry(t.Context(), entry, "archive"); !errors.Is(err, copyErr) {
		t.Fatalf("move failed with %v, want %v", err, copyErr)
	}
	if len(client.copyInputs) != 1 || len(client.deleteInputs) != 0 {
		t.Fatalf("unexpected number of copies %d or deletes %d", len(client.copyInputs), len(client.deleteInputs))
	}
}

// TestMoveDirectoryEntryRollback verifies S3 receives distinct delete keys for both destination kinds.
func TestMoveDirectoryEntryRollback(t *testing.T) {
	copyErr := errors.New("copy failed")
	source := &s3.ListObjectsV2Output{Contents: []types.Object{
		{Key: aws.String("scope/src/pair")},
		{Key: aws.String("scope/src/pair/child")},
	}}
	client := &fakeS3{
		copyErr: copyErr,
		headByKey: map[string]*s3.HeadObjectOutput{
			"scope/src/pair": {ETag: aws.String("revision")},
		},
		listSeq: []*s3.ListObjectsV2Output{
			source, {}, source,
			{Contents: []types.Object{{Key: aws.String("scope/dst/pair/"), Size: aws.Int64(0), ETag: aws.String("pair-revision")}}},
			{Contents: []types.Object{{Key: aws.String("scope/dst/"), Size: aws.Int64(0), ETag: aws.String("root-revision")}}},
		},
	}
	disk := &driver{client: client, bucket: "bucket", prefix: "scope"}
	err := disk.MoveEntry(t.Context(), storagecore.Entry{Path: "src", IsDir: true}, "dst")
	if !errors.Is(err, copyErr) {
		t.Fatalf("move error = %v, want %v", err, copyErr)
	}
	var keys []string
	for _, input := range client.deleteInputs {
		keys = append(keys, aws.ToString(input.Key))
	}
	want := []string{"scope/dst/pair", "scope/dst/pair/", "scope/dst/"}
	if !slices.Equal(keys, want) {
		t.Fatalf("rollback keys = %q, want %q", keys, want)
	}
	if aws.ToString(client.deleteInputs[1].IfMatch) != "pair-revision" || aws.ToString(client.deleteInputs[2].IfMatch) != "root-revision" {
		t.Fatal("rollback did not use the observed marker ETags")
	}
}

// TestExplicitDirectoryProbeFailures reports source listing errors and rejects a bad provider response before writing.
func TestExplicitDirectoryProbeFailures(t *testing.T) {
	failed := errors.New("list failed")
	client := &fakeS3{listErr: failed}
	disk := &driver{client: client, bucket: "bucket", prefix: "scope"}
	entry := storagecore.Entry{Path: "src", IsDir: true}
	if err := disk.MoveEntry(t.Context(), entry, "dst"); !errors.Is(err, failed) {
		t.Fatalf("move returned %v, want listing error", err)
	}

	for _, tc := range []struct {
		page *s3.ListObjectsV2Output
		want string
	}{
		{&s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("scope/outside/report")}}}, "outside"},
		{&s3.ListObjectsV2Output{IsTruncated: aws.Bool(true)}, "did not advance"},
		{&s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("scope/src/data/"), Size: aws.Int64(7)}}}, "contains object data"},
		{&s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("scope/src/"), Size: aws.Int64(0)}}}, "specific ETag"},
	} {
		provider := &fakeS3{listSeq: []*s3.ListObjectsV2Output{
			{Contents: []types.Object{{Key: aws.String("scope/src/")}}}, {}, tc.page,
		}}
		disk := &driver{client: provider, bucket: "bucket", prefix: "scope"}
		err := disk.MoveEntry(t.Context(), entry, "dst")
		if err == nil || !strings.Contains(err.Error(), tc.want) || len(provider.putInputs) != 0 || len(provider.deleteInputs) != 0 {
			t.Fatalf("move returned %v, with %d writes and %d deletes", err, len(provider.putInputs), len(provider.deleteInputs))
		}
	}
}

// TestDeleteDirectoryEntryProtectsMarkerData checks that only a verified empty marker can be deleted.
func TestDeleteDirectoryEntryProtectsMarkerData(t *testing.T) {
	for _, tc := range []struct {
		name     string
		items    []types.Object
		want     error
		revision string
	}{
		{name: "missing"},
		{name: "object with data", items: []types.Object{{Key: aws.String("reports/"), Size: aws.Int64(7), ETag: aws.String("data")}}, want: storagecore.ErrUnsupported},
		{name: "missing size", items: []types.Object{{Key: aws.String("reports/"), ETag: aws.String("unknown")}}, want: storagecore.ErrUnsupported},
		{name: "missing revision", items: []types.Object{{Key: aws.String("reports/"), Size: aws.Int64(0)}}, want: storagecore.ErrUnsupported},
		{name: "wildcard revision", items: []types.Object{{Key: aws.String("reports/"), Size: aws.Int64(0), ETag: aws.String("*")}}, want: storagecore.ErrUnsupported},
		{name: "empty marker", items: []types.Object{{Key: aws.String("reports/"), Size: aws.Int64(0), ETag: aws.String("empty")}}, revision: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeS3{listOut: &s3.ListObjectsV2Output{Contents: tc.items}}
			d := &driver{client: f, bucket: "bucket"}
			if err := d.DeleteEntry(t.Context(), storagecore.Entry{Path: "reports", IsDir: true}); !errors.Is(err, tc.want) {
				t.Fatalf("delete: %v, want %v", err, tc.want)
			}
			if tc.revision == "" {
				if len(f.deleteInputs) != 0 {
					t.Fatal("delete request sent without a verified marker")
				}
			} else if len(f.deleteInputs) != 1 || aws.ToString(f.deleteInputs[0].IfMatch) != tc.revision {
				t.Fatal("expected one conditional marker deletion")
			}
		})
	}
}

// TestMoveDirectoryEntryRejectsRepeatedPageToken stops a pagination cycle before mutating data.
func TestMoveDirectoryEntryRejectsRepeatedPageToken(t *testing.T) {
	client := &fakeS3{listSeq: []*s3.ListObjectsV2Output{
		{Contents: []types.Object{{Key: aws.String("src/report.txt")}}},
		{},
		{IsTruncated: aws.Bool(true), NextContinuationToken: aws.String("first"), Contents: []types.Object{{Key: aws.String("src/report.txt")}}},
		{IsTruncated: aws.Bool(true), NextContinuationToken: aws.String("second")},
		{IsTruncated: aws.Bool(true), NextContinuationToken: aws.String("first")},
	}}
	disk := &driver{client: client, bucket: "bucket"}
	err := disk.MoveEntry(t.Context(), storagecore.Entry{Path: "src", IsDir: true}, "dst")
	if !errors.Is(err, storagecore.ErrUnsupported) || !strings.Contains(err.Error(), "did not advance") {
		t.Fatalf("move returned %v, want a pagination error", err)
	}
	if len(client.listInputs) != 5 || len(client.putInputs) != 0 || len(client.copyInputs) != 0 || len(client.deleteInputs) != 0 {
		t.Fatal("move continued after the listing returned a repeated token")
	}
}

// TestDirectoryDeletionReportsChangedMarker verifies that each directory deletion path uses the observed ETag.
func TestDirectoryDeletionReportsChangedMarker(t *testing.T) {
	for _, tc := range []struct {
		name   string
		delete func(*driver) error
	}{
		{"typed", func(d *driver) error {
			return d.DeleteEntry(t.Context(), storagecore.Entry{Path: "reports", IsDir: true})
		}},
		{"path based", func(d *driver) error { return d.Delete(t.Context(), "reports") }},
		{"move cleanup", func(d *driver) error { return d.DeleteMoveDirectory(t.Context(), "reports") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &fakeS3{
				headByKey: map[string]*s3.HeadObjectOutput{"reports/": {}},
				listOut:   &s3.ListObjectsV2Output{Contents: []types.Object{{Key: aws.String("reports/"), Size: aws.Int64(0), ETag: aws.String(`"original"`)}}},
				delErr:    &smithy.GenericAPIError{Code: "PreconditionFailed"},
			}
			disk := &driver{client: client, bucket: "bucket"}
			if err := tc.delete(disk); !errors.Is(err, storagecore.ErrConflict) {
				t.Fatalf("delete returned %v, want ErrConflict", err)
			}
			if len(client.deleteInputs) != 1 || aws.ToString(client.deleteInputs[0].IfMatch) != `"original"` {
				t.Fatal("expected exactly one delete using the original ETag")
			}
		})
	}
}
