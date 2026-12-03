<p align="center">
  <img src="https://raw.githubusercontent.com/goforj/storage/main/docs/images/logo.png" width="300" alt="storage logo">
</p>

<p align="center">
  A fast, ergonomic, multi-driver storage library for Go.
</p>

<p align="center">
  <a href="https://pkg.go.dev/github.com/goforj/storage"><img src="https://pkg.go.dev/badge/github.com/goforj/storage.svg" alt="Go Reference"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="License: MIT"></a>
  <a href="https://github.com/goforj/storage/actions/workflows/ci.yml"><img src="https://github.com/goforj/storage/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://golang.org"><img src="https://img.shields.io/badge/go-1.24%2F1.25%2F1.26+-blue?logo=go" alt="Go version"></a>
  <a href="https://codecov.io/gh/goforj/storage"><img src="https://codecov.io/gh/goforj/storage/graph/badge.svg?token=BPR5IIC5F9"/></a>
  <!-- goforj:release-badges:start -->
<img src="https://img.shields.io/github/v/tag/goforj/storage?label=version&sort=semver&filter=%21driver%2A" alt="Latest tag">
  <a href="https://github.com/goforj/storage/releases"><img src="https://img.shields.io/badge/dynamic/json?url=https%3A%2F%2Fraw.githubusercontent.com%2Fgoforj%2Fstorage%2Frelease-badges%2Frelease.json&amp;query=%24.count&amp;label=releases&amp;color=blue" alt="Published GitHub release count"></a>
<!-- goforj:release-badges:end -->
</p>

<!-- goforj:navigation:start -->
<p align="center">
  <a href="#quickstart">Quick Start</a> ·
  <a href="#install">Install</a> ·
  <a href="#driver-matrix">Drivers</a> ·
  <a href="#testing-with-fakes">Testing</a> ·
  <a href="#benchmarks">Benchmarks</a> ·
  <a href="#api-index">API</a> ·
  <a href="#development">Development</a>
</p>
<!-- goforj:navigation:end -->

Read, write, and list files through one Go interface. Choose a driver for each disk. Use a local directory for development, or a remote backend such as S3 for shared storage. Use a manager when backups, uploads, and assets need separate disks.

## Quickstart

Write and read a file on a local disk. Open an existing Go module that uses Go 1.25.0 or newer, then add Storage and the local driver.

```sh
go get github.com/goforj/storage github.com/goforj/storage/driver/localstorage
```

```go
package main

import (
	"fmt"
	"log"

	"github.com/goforj/storage"
	"github.com/goforj/storage/driver/localstorage"
)

func main() {
	// The local driver creates the root directory if needed.
	disk, err := storage.Build(localstorage.Config{Root: "./data"})
	if err != nil {
		log.Fatalf("open local disk: %v", err)
	}

	// Paths are relative to the disk root, so this file lives under ./data.
	const path = "notes/hello.txt"
	if err := disk.Put(path, []byte("hello from storage")); err != nil {
		log.Fatalf("write %s: %v", path, err)
	}

	body, err := disk.Get(path)
	if err != nil {
		log.Fatalf("read %s: %v", path, err)
	}
	fmt.Println(string(body))
	// Output: hello from storage
}
```

### Copy, move, and delete

Add these calls at the end of `main`.

```go
// Work on a copy so the original stays in notes.
if err := disk.Copy("notes/hello.txt", "notes/hello-copy.txt"); err != nil {
	log.Fatal(err)
}
if err := disk.Move("notes/hello-copy.txt", "archive/hello.txt"); err != nil {
	log.Fatal(err)
}

// Read from the destination to verify the move before cleanup.
archived, err := disk.Get("archive/hello.txt")
if err != nil {
	log.Fatal(err)
}
fmt.Println("Archived copy:", string(archived))
// Output: Archived copy: hello from storage

if err := disk.Delete("archive/hello.txt"); err != nil {
	log.Fatal(err)
}
```

## Install

Add the Storage module and the driver you use. For S3, run the following command in your Go module.

```sh
go get github.com/goforj/storage github.com/goforj/storage/driver/s3storage
```

<a id="capability-matrix"></a>
<a id="file-transfers"></a>

## Driver Matrix

All drivers read and write byte slices. S3 and Azure Blob also support [streaming objects](#objects).

| Driver | Use it for | File copy | File or directory move | Access URL |
| ---: | --- | --- | --- | --- |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/localstorage"><img src="https://img.shields.io/badge/local-4C8EDA?logo=files&logoColor=white" alt="local"></a> | Files on a local or mounted filesystem | Streamed, atomic replace | Native rename | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/memorystorage"><img src="https://img.shields.io/badge/memory-667085?logo=buffer&logoColor=white" alt="memory"></a> | In-process storage and application tests | In-memory clone | Atomic rekey for files. Directories use copy, then content-checked delete. | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/redisstorage"><img src="https://img.shields.io/badge/redis-CB3837?logo=redis&logoColor=white" alt="redis"></a> | Small blobs shared across processes | Whole value, transactional | Transactional for files. Directories use copy, then revision-checked delete. | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/ftpstorage"><img src="https://img.shields.io/badge/ftp-FF8C00?logo=filezilla&logoColor=white" alt="ftp"></a> | Existing FTP servers | Streamed, staged upload | Server rename | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/sftpstorage"><img src="https://img.shields.io/badge/sftp-1F6FEB?logo=gnu-bash&logoColor=white" alt="sftp"></a> | File transfers over SSH | Streamed, atomic replace | POSIX rename | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/s3storage"><img src="https://img.shields.io/badge/s3-569A31?logo=files&logoColor=white" alt="s3"></a> | Amazon S3 and compatible stores such as RustFS | Server-side, preserves metadata | Copy, then ETag-checked delete | Signed GET, 15 min |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/gcsstorage"><img src="https://img.shields.io/badge/gcs-4285F4?logo=googlecloud&logoColor=white" alt="gcs"></a> | Google Cloud Storage buckets | Server-side, preserves metadata | Copy, then generation-checked delete | Signed GET, 15 min on GCS |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/azureblobstorage"><img src="https://img.shields.io/badge/azureblob-0078D4?logo=files&logoColor=white" alt="azureblob"></a> | Azure Blob Storage containers | Streamed, preserves portable metadata | Copy, then ETag-checked delete | Read SAS, 15 min with account key |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/smbstorage"><img src="https://img.shields.io/badge/smb-2563EB?logo=files&logoColor=white" alt="smb"></a> | Direct connections to Windows and NAS file shares | Streamed, staged replacement | Server rename | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/dropboxstorage"><img src="https://img.shields.io/badge/dropbox-0061FF?logo=dropbox&logoColor=white" alt="dropbox"></a> | Dropbox files and folders | Buffered download and upload | Provider move | Temporary file link |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/googledrivestorage"><img src="https://img.shields.io/badge/googledrive-4285F4?logo=googledrive&logoColor=white" alt="googledrive"></a> | Google Drive folders and Shared Drives | Provider copy, unused destination | Rename or reparent by ID | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/onedrivestorage"><img src="https://img.shields.io/badge/onedrive-0078D4?logo=files&logoColor=white" alt="onedrive"></a> | OneDrive and SharePoint document libraries | Buffered download and upload | Rename or reparent by ID | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/webdavstorage"><img src="https://img.shields.io/badge/webdav-64748B?logo=files&logoColor=white" alt="webdav"></a> | WebDAV collections such as Nextcloud | Server COPY, unused destination | Server MOVE | Unsupported |
| <a href="https://pkg.go.dev/github.com/goforj/storage/driver/rclonestorage"><img src="https://img.shields.io/badge/rclone-5A45FF?logo=rclone&logoColor=white" alt="rclone"></a> | Any [Rclone remote](https://rclone.org/overview/), subject to its capabilities | Provider-native or streamed | Copy, then delete for files. Directories use copy, then content-checked delete. | Remote-dependent |

<a id="directories-and-access"></a>

**Directory deletion.** Dropbox, Google Drive, OneDrive, and WebDAV return `ErrUnsupported`. S3, GCS, and Azure Blob delete empty directory markers only. The other drivers delete empty directories, subject to remote support for Rclone.

All drivers provide `Stat`, `Exists`, `List`, `ListPage`, and `Walk` for logical paths. See the [integration fixtures](integration/README.md#fixtures) for how each driver is tested.

Select a driver badge for its Go package documentation, including the full `Config` field list.

See [FTP writes](#ftpstorage-config), [SFTP connections](#sftpstorage-config), and [S3 transfers](driver/s3storage/doc.go) for driver-specific behavior. For shared operations, see [directory moves](#storage-move) and [listing pages](#pagedstorage-listpage).

## Testing with fakes

Use `storagetest.Fake(t)` to write and read files in memory during a test.

```go
package notes

import (
	"testing"

	"github.com/goforj/storage/storagetest"
)

// TestWriteNote starts with an empty disk to isolate the write from other tests.
func TestWriteNote(t *testing.T) {
	disk := storagetest.Fake(t)
	if err := disk.Put("notes/hello.txt", []byte("hello from storage")); err != nil {
		t.Fatal(err)
	}

	got, err := disk.Get("notes/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello from storage" {
		t.Fatalf("unexpected note contents: %s", got)
	}
}
```

Use `storagetest.FakeManager` when the code under test selects a disk by name.

## Benchmarks

- **Streaming reads.** An 8 MiB read from RustFS allocated about **31 KiB** with the S3 streaming API and **20 MiB** with `Get`. [Benchmark results and reproduction steps](docs/bench/README.md)
- **Transfer integrity.** Each of eight fixtures uploaded and downloaded **100 GB**, with a SHA-256 check on every object. [Recorded transfer run](examples/transfer/README.md#recorded-run)

<!-- bench:embed:start -->

<details>
<summary>Copy results and benchmark charts</summary>

**8 MiB copy on local benchmark fixtures**

| Fixture | ms/op | KiB allocated/op | Allocations/op |
| --- | ---: | ---: | ---: |
| local | 8.851 | 35.9 | 89.1 |
| memory | 0.289 | 8192.6 | 11.0 |
| rclone_local | 11.668 | 75.5 | 146.4 |
| ftp | 2.770 | 100.1 | 422.1 |
| sftp | 85.930 | 19702.5 | 6542.2 |
| redis | 5.794 | 8211.6 | 241.0 |
| gcs | 12.036 | 16791.0 | 1208.4 |
| s3 | 32.221 | 78.6 | 934.4 |
| rclone_s3 | 67.041 | 126.9 | 1573.0 |

![Storage benchmark latency chart](docs/bench/benchmarks_ns.svg?t=dba88acd5e3c)

![Storage benchmark allocated bytes chart](docs/bench/benchmarks_bytes.svg?t=dba88acd5e3c)

![Storage benchmark allocation count chart](docs/bench/benchmarks_allocs.svg?t=dba88acd5e3c)

![Storage benchmark iteration chart](docs/bench/benchmarks_ops.svg?t=dba88acd5e3c)

</details>
<!-- bench:embed:end -->

## API reference

<!-- api:embed:start -->

## API Index

| Group | Functions |
|------:|-----------|
| **Files** | [Storage](#storage) · [Copy](#storage-copy) · [Delete](#storage-delete) · [Exists](#storage-exists) · [Get](#storage-get) · [Move](#storage-move) · [Put](#storage-put) · [Stat](#storage-stat) · [URL](#storage-url) |
| **Directories** | [CountFiles](#countfiles) · [Entry](#entry) · [ListPageResult](#listpageresult) · [PagedStorage](#pagedstorage) · [PagedStorage.ListPage](#pagedstorage-listpage) · [PaginateEntries](#paginateentries) · [List](#storage-list) · [MakeDir](#storage-makedir) · [Walk](#storage-walk) |
| **Construction** | [Build](#build) · [DriverConfig](#driverconfig) · [DriverFactory](#driverfactory) · [ResolvedConfig](#resolvedconfig) · [s3storage.PrepareBucketContext](#s3storage-preparebucketcontext) |
| **Manager** | [Config](#config) · [DiskName](#diskname) · [Manager](#manager) · [Manager.Close](#manager-close) · [Manager.Default](#manager-default) · [Manager.Disk](#manager-disk) · [New](#new) · [RegisterDriver](#registerdriver) |
| **Context** | [BuildContext](#buildcontext) · [CountFilesContext](#countfilescontext) · [WithContext](#storage-withcontext) |
| **Streaming** | [Objects](#objects) |
| **Paths** | [JoinPrefix](#joinprefix) · [NormalizePath](#normalizepath) |
| **Driver Config** | [Config.DriverName](#config-drivername) · [Config.ResolvedConfig](#config-resolvedconfig) · [azureblob](#azureblobstorage-config) · [dropbox](#dropboxstorage-config) · [ftp](#ftpstorage-config) · [gcs](#gcsstorage-config) · [googledrive](#googledrivestorage-config) · [local](#localstorage-config) · [memory](#memorystorage-config) · [onedrive](#onedrivestorage-config) · [rclone](#rclonestorage-config) · [redis](#redisstorage-config) · [s3](#s3storage-config) · [sftp](#sftpstorage-config) · [smb](#smbstorage-config) · [webdav](#webdavstorage-config) |
| **Driver Constructors** | [azureblob](#azureblobstorage-new) · [dropbox](#dropboxstorage-new) · [ftp](#ftpstorage-new) · [gcs](#gcsstorage-new) · [googledrive](#googledrivestorage-new) · [local](#localstorage-new) · [memory](#memorystorage-new) · [onedrive](#onedrivestorage-new) · [rclone](#rclonestorage-new) · [redis](#redisstorage-new) · [s3](#s3storage-new) · [sftp](#sftpstorage-new) · [smb](#smbstorage-new) · [webdav](#webdavstorage-new) |
| **Rclone Config** | [LocalRemote](#rclonestorage-localremote) · [MustRenderLocal](#rclonestorage-mustrenderlocal) · [MustRenderS3](#rclonestorage-mustrenders3) · [RenderLocal](#rclonestorage-renderlocal) · [RenderS3](#rclonestorage-renders3) · [S3Remote](#rclonestorage-s3remote) |


<a id="core"></a>

## Files

### <a id="storage"></a>Storage

Storage is the public interface for interacting with a storage backend.

Semantics:
- Put overwrites an existing object at the same path.
- MakeDir creates a directory-like prefix and may be implemented as a
backend-specific directory marker on object stores.
- List is one-level, non-recursive, and sorted lexicographically by Path.
- List with an empty path lists from the disk root or prefix root.
- Walk visits entries recursively in deterministic, driver-specific order.
List and Walk reject backend names that cannot round-trip through the path API.
- URL returns a usable access URL when the driver supports it.
- Copy overwrites the destination object when the backend supports copy semantics.
- Move relocates an object or directory tree and may be implemented as copy followed by delete.
Directory moves roll back destination entries if copying fails. A failure while deleting
the source may leave a complete destination alongside the undeleted source remainder.
Reserve the destination for an emulated move. Some backends also require exclusive
access to the source because they cannot condition deletion on its original revision.
- Unsupported operations should return ErrUnsupported.

### <a id="storage-copy"></a>Storage.Copy

Copy copies the object at src to dst.

### <a id="storage-delete"></a>Storage.Delete

Delete removes the object at path.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
const path = "docs/readme.txt"
if err := disk.Put(path, []byte("hello")); err != nil {
	log.Fatalf("write file: %v", err)
}
if err := disk.Delete(path); err != nil {
	log.Fatalf("delete file: %v", err)
}

exists, err := disk.Exists(path)
if err != nil {
	log.Fatalf("check whether file exists: %v", err)
}
fmt.Println(exists)
// Output: false
```

### <a id="storage-exists"></a>Storage.Exists

Exists reports whether an object exists at path.

### <a id="storage-get"></a>Storage.Get

Get reads the object at path.

### <a id="storage-move"></a>Storage.Move

Move moves the object or directory tree at src to dst.

For directory moves implemented as copy and delete, reserve the destination
for the move. If source deletion fails, the complete destination and some
source entries can both remain.

Pause writes to the source during Rclone moves. Rclone checks the source
before deleting it in a separate step. If it detects a change, it returns
ErrConflict and keeps the changed source.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/readme.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}

if err := disk.Move("docs/readme.txt", "archive/readme.txt"); err != nil {
	log.Fatal(err)
}
data, err := disk.Get("archive/readme.txt")
if err != nil {
	log.Fatal(err)
}
fmt.Println(string(data))
// Output: hello
```

### <a id="storage-put"></a>Storage.Put

Put writes an object at path, overwriting any existing object.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/readme.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}

entry, err := disk.Stat("docs/readme.txt")
if err != nil {
	log.Fatal(err)
}
fmt.Println(entry.Path, entry.Size)
// Output: docs/readme.txt 5
```

### <a id="storage-stat"></a>Storage.Stat

Stat returns the entry at path.

### <a id="storage-url"></a>Storage.URL

URL returns a usable access URL when the driver supports it.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}

if err := disk.Put("docs/readme.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}

_, err = disk.URL("docs/readme.txt")
fmt.Println("URL unsupported:", errors.Is(err, storage.ErrUnsupported))
// Output: URL unsupported: true
```

## Directories

### <a id="countfiles"></a>CountFiles

CountFiles returns the recursive count of non-directory entries under path.

CountFiles uses Walk under the hood, so it works across drivers that support
recursive traversal.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/readme.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/archive/guide.txt", []byte("guide")); err != nil {
	log.Fatal(err)
}
total, err := storage.CountFiles(disk, "docs")
if err != nil {
	log.Fatal(err)
}
fmt.Println(total)
// Output: 2
```

### <a id="entry"></a>Entry

Entry represents an item returned by List.

Path is relative to the storage namespace, not an OS-native path.
Directory-like entries are listing artifacts, not a promise of POSIX-style
storage semantics.

### <a id="listpageresult"></a>ListPageResult

ListPageResult describes a paginated one-level directory listing.

### <a id="pagedstorage"></a>PagedStorage

PagedStorage exposes paginated one-level listing when a backend can support it.
Use Storage for the common path and type-assert to PagedStorage when you need
backend-driven pagination.

### <a id="pagedstorage-listpage"></a>PagedStorage.ListPage

ListPage returns one page of immediate children under path.

Most drivers fetch the full current listing on each call. On S3, use
WalkObjectsContext to process one provider page at a time.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/a.txt", []byte("a")); err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/b.txt", []byte("b")); err != nil {
	log.Fatal(err)
}
paged, ok := disk.(storage.PagedStorage)
if !ok {
	log.Fatal("disk does not support pagination")
}

for offset := 0; ; {
	page, err := paged.ListPage("docs", offset, 1)
	if err != nil {
		log.Fatal(err)
	}
	for _, entry := range page.Entries {
		fmt.Println(entry.Path)
		// Output:
		// docs/a.txt
		// docs/b.txt
	}
	if !page.HasMore {
		break
	}
	offset += len(page.Entries)
}
```

### <a id="paginateentries"></a>PaginateEntries

PaginateEntries returns a clamped page without mutating the caller's entry slice.

```go
entries := []storage.Entry{{Path: "a.txt"}, {Path: "b.txt"}, {Path: "c.txt"}}
page := storage.PaginateEntries(entries, 1, 1)
fmt.Println(page.Entries[0].Path, page.HasMore)
// Output: b.txt true
```

### <a id="storage-list"></a>Storage.List

List returns the immediate children under path.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/readme.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}

entries, err := disk.List("docs")
if err != nil {
	log.Fatal(err)
}
for _, entry := range entries {
	fmt.Println(entry.Path)
}
// Output: docs/readme.txt
```

### <a id="storage-makedir"></a>Storage.MakeDir

MakeDir creates a directory-like entry at path.

### <a id="storage-walk"></a>Storage.Walk

Walk visits entries recursively in deterministic path order.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
if err := disk.Put("docs/archive/guide.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}

if err := disk.Walk("docs", func(entry storage.Entry) error {
	fmt.Println(entry.Path)
	// Output:
	// docs/archive
	// docs/archive/guide.txt
	return nil
}); err != nil {
	log.Fatal(err)
}
```

## Construction

### <a id="build"></a>Build

Build constructs a single storage backend from a typed driver config without
a Manager.

### <a id="driverconfig"></a>DriverConfig

DriverConfig is implemented by typed driver configs such as localstorage.Config or
s3storage.Config. It is the public config boundary for Manager and Build.

### <a id="driverfactory"></a>DriverFactory

DriverFactory constructs a Storage for a given normalized disk configuration.

### <a id="resolvedconfig"></a>ResolvedConfig

ResolvedConfig is the normalized internal config passed to registered drivers.
Users should prefer typed driver configs and treat this as registry adapter
glue, not the primary construction API.

### <a id="s3storage-preparebucketcontext"></a>s3storage.PrepareBucketContext

PrepareBucketContext creates a missing bucket using the same configuration and credentials as the driver.
Existing buckets are unchanged. Permission failures never trigger a creation attempt.

```go
// Start the backup demo's RustFS container before running this example.
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()

cfg := s3storage.Config{
	Bucket:          "storage-demo",
	Region:          "us-east-1",
	Endpoint:        "http://127.0.0.1:19000",
	UsePathStyle:    true,
	AccessKeyID:     "storage-demo",
	SecretAccessKey: "storage-demo-password",
}
if err := s3storage.PrepareBucketContext(ctx, cfg); err != nil {
	log.Fatalf("prepare S3 bucket: %v", err)
}
fmt.Println("bucket ready")
// Output: bucket ready
```

## Manager

### <a id="config"></a>Config

Config defines named disks using typed driver configs.

### <a id="diskname"></a>DiskName

DiskName is a typed identifier for configured disks.

### <a id="manager"></a>Manager

Manager holds named storage disks.

### <a id="manager-close"></a>Manager.Close

Close releases all initialized disks once in reverse deterministic construction order.

### <a id="manager-default"></a>Manager.Default

Default returns the default disk or panics if misconfigured.

### <a id="manager-disk"></a>Manager.Disk

Disk returns a named disk or an error if it does not exist.

### <a id="new"></a>New

New constructs a Manager and eagerly initializes all disks.

```go
manager, err := storage.New(storage.Config{
	Default: "scratch",
	Disks: map[storage.DiskName]storage.DriverConfig{
		"scratch": memorystorage.Config{},
		"uploads": memorystorage.Config{},
	},
})
if err != nil {
	log.Fatal(err)
}
uploads, err := manager.Disk("uploads")
if err != nil {
	log.Fatal(err)
}

if err := uploads.Put("notes/hello.txt", []byte("hello")); err != nil {
	log.Fatal(err)
}
// Both disks use the same path without sharing files.
exists, err := manager.Default().Exists("notes/hello.txt")
if err != nil {
	log.Fatal(err)
}
fmt.Println("On the default disk:", exists)
// Output: On the default disk: false

if err := manager.Close(); err != nil {
	log.Fatal(err)
}
```

### <a id="registerdriver"></a>RegisterDriver

RegisterDriver makes a driver available to the Manager. It panics on duplicate registrations.

## Context

### <a id="buildcontext"></a>BuildContext

BuildContext constructs a single storage backend from a typed driver config
using the caller-provided context.

```go
ctx, cancel := context.WithCancel(context.Background())
cancel()
_, err := storage.BuildContext(ctx, memorystorage.Config{})
fmt.Println(errors.Is(err, context.Canceled))
// Output: true
```

### <a id="countfilescontext"></a>CountFilesContext

CountFilesContext returns the recursive count of non-directory entries under
path using the caller-provided context.

### <a id="storage-withcontext"></a>Storage.WithContext

WithContext returns a derived storage handle bound to ctx for subsequent operations. Closing a derived handle also closes the shared driver if it supports Close. Let the owner close the disk after all users finish.

```go
disk, err := storage.Build(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}

ctx, cancel := context.WithCancel(context.Background())
cancel()

_, err = disk.WithContext(ctx).Get("docs/readme.txt")
fmt.Println(errors.Is(err, context.Canceled))
// Output: true
```

## Streaming

### <a id="objects"></a>Objects

Objects returns a driver's streaming object capability. Each streaming call
takes its own context. Unsupported drivers return ErrUnsupported.

Download with OpenObjectContext and close the returned reader. Upload with
PutObjectContext and pass the reader's exact byte count. WalkObjectsContext
visits objects one provider page at a time. For a direct driver handle, call
storagecore.Objects.

```go
// Run the RustFS backup demo first to create the bucket.
ctx := context.Background()
disk, err := storage.Build(s3storage.Config{
	Bucket:          "storage-demo",
	Region:          "us-east-1",
	Endpoint:        "http://127.0.0.1:19000",
	UsePathStyle:    true,
	AccessKeyID:     "storage-demo",
	SecretAccessKey: "storage-demo-password",
})
if err != nil {
	log.Fatalf("build S3 disk: %v", err)
}
objects, err := storage.Objects(disk)
if err != nil {
	log.Fatalf("open object streaming API: %v", err)
}
body := strings.NewReader("hello from storage")
info, err := objects.PutObjectContext(ctx, "stream.txt", body, storagecore.PutObjectOptions{
	Size: body.Size(),
})
if err != nil {
	log.Fatalf("upload object: %v", err)
}
fmt.Println(info.Key, info.Size)
// Output: stream.txt 18
```

## Paths

### <a id="joinprefix"></a>JoinPrefix

JoinPrefix combines a disk prefix with a path using slash separators.

```go
fmt.Println(storage.JoinPrefix("assets", "logo.svg"))
// Output: assets/logo.svg
```

### <a id="normalizepath"></a>NormalizePath

NormalizePath cleans a user path, normalizes separators, and rejects attempts
to escape the disk root or prefix root.

The empty string and root-like inputs normalize to the logical root.

```go
path, err := storage.NormalizePath(" /avatars//user-1.png ")
if err != nil {
	log.Fatal(err)
}
fmt.Println(path)
// Output: avatars/user-1.png
```

## Driver Config

### <a id="config-drivername"></a>Config.DriverName

DriverName returns the name used to look up the driver in the registry.

### <a id="config-resolvedconfig"></a>Config.ResolvedConfig

ResolvedConfig translates the typed config into the settings the driver factory receives.

### <a id="azureblobstorage-config"></a>azureblobstorage.Config

Config selects a container and either an Entra-authenticated account URL or
a connection string. The container must already exist.

Set AccountURL to use Azure Identity. Use ConnectionString for account-key authentication or Azurite. Signed read URLs require a connection string with an account key. Streaming uploads support blobs up to 3.05 TiB.

### <a id="dropboxstorage-config"></a>dropboxstorage.Config

Config defines a Dropbox-backed storage disk.

### <a id="ftpstorage-config"></a>ftpstorage.Config

Config defines an FTP-backed storage disk.

Uploads write directly by default. An interruption can leave a partial file.
Enable StagedWrites to upload to a temporary file and publish it by rename.
Replacing a file this way requires rename permission and server support.

Copy always stages the upload and uses two concurrent sessions. If the
server rejects the rename, the existing destination stays in place.

### <a id="gcsstorage-config"></a>gcsstorage.Config

Config defines a GCS-backed storage disk.

### <a id="googledrivestorage-config"></a>googledrivestorage.Config

Config scopes the disk to a Google Drive folder or Shared Drive.

Provide a token source and the folder or Shared Drive ID. Duplicate names within a folder return ErrConflict. Share one disk handle to coordinate concurrent writes to the same path. Coordinate writers that use separate handles or processes in your application. Workspace documents and shortcuts need provider-specific handling.

### <a id="localstorage-config"></a>localstorage.Config

Config defines local storage rooted at a filesystem path.

Enable BufferedWrites for scratch files, caches, or other data you can recreate. Put and Copy still replace files atomically. By default they sync file data before replacement. Buffered writes let the OS flush later, so a crash can lose a write that already returned successfully.

### <a id="memorystorage-config"></a>memorystorage.Config

Config defines an in-memory storage disk.

### <a id="onedrivestorage-config"></a>onedrivestorage.Config

Config scopes Graph operations to one drive and optionally an existing folder.
An empty DriveID selects the signed-in user's OneDrive.

Provide a Microsoft Graph token source. For SharePoint files, use the document library's drive ID. Uploads and copies are limited to 250 MB.

### <a id="rclonestorage-config"></a>rclonestorage.Config

Config defines an rclone-backed storage disk.

All disks in a process share one rclone configuration. Define the remotes together and select each by name. Rclone 1.76 blocks HTTPS-to-HTTP redirects by default.

### <a id="redisstorage-config"></a>redisstorage.Config

Config defines a Redis-backed storage disk for distributed temporary blobs.

When upgrading from v0.4.6 or earlier, stop all storage clients sharing a database and prefix, upgrade them together, then restart them. Older clients cannot read the v2 index written by newer clients.

### <a id="s3storage-config"></a>s3storage.Config

Config defines an S3-backed storage disk.

### <a id="sftpstorage-config"></a>sftpstorage.Config

Config defines an SFTP-backed storage disk.

Set KnownHostsPath to verify the server's host key. Use InsecureIgnoreHostKey only in controlled tests.

Each disk pools up to eight connections and allows two SSH handshakes at a time. Buffered reads retry once after a dropped connection while the context is active.

If you cancel a write, let cleanup finish before closing the disk. A .storage-tmp- file may remain if cleanup cannot reach the server.

### <a id="smbstorage-config"></a>smbstorage.Config

Config defines an authenticated SMB disk rooted at a share.

The driver uses NTLM credentials over SMB 2 or 3 and requires signing. Set permissions on the share and filesystem. Enforce encryption on the server if your network requires it.

### <a id="webdavstorage-config"></a>webdavstorage.Config

Config selects a WebDAV collection and optional basic authentication credentials.
Use the full collection endpoint, such as a Nextcloud user's files URL.

Copy and move require an unused destination. File deletion requires a strong ETag and a server that honors If-Match. Support for other operations depends on the server.

## Driver Constructors

### <a id="azureblobstorage-new"></a>azureblobstorage.New

New prepares a client without contacting Azure or creating a container.

```go
disk, err := azureblobstorage.New(azureblobstorage.Config{
	Container:       "backups",
	ConnectionString: os.Getenv("AZURE_STORAGE_CONNECTION_STRING"),
})
if err != nil {
	log.Fatal(err)
}
```

### <a id="dropboxstorage-new"></a>dropboxstorage.New

New prepares a Dropbox disk using an access token.

```go
disk, err := dropboxstorage.New(dropboxstorage.Config{
	Token: os.Getenv("DROPBOX_ACCESS_TOKEN"),
})
if err != nil {
	log.Fatal(err)
}
```

### <a id="ftpstorage-new"></a>ftpstorage.New

New connects to an existing FTP server using the supplied credentials.

```go
disk, err := ftpstorage.New(ftpstorage.Config{
	Host:     "files.example.com",
	User:     "backups",
	Password: os.Getenv("FTP_PASSWORD"),
})
if err != nil {
	log.Fatal(err)
}
defer disk.(io.Closer).Close()
```

### <a id="gcsstorage-new"></a>gcsstorage.New

New opens a GCS disk for an existing bucket. This example uses Google Application Default Credentials.

```go
disk, err := gcsstorage.New(gcsstorage.Config{
	Bucket: "uploads",
})
if err != nil {
	log.Fatal(err)
}
defer disk.(io.Closer).Close()
```

### <a id="googledrivestorage-new"></a>googledrivestorage.New

New prepares a Google Drive disk that calls your token source for each request.

```go
disk, err := googledrivestorage.New(googledrivestorage.Config{
	FolderID: "backup-folder-id",
	TokenSource: func(context.Context) (string, error) {
		return os.Getenv("GOOGLE_DRIVE_ACCESS_TOKEN"), nil
	},
})
if err != nil {
	log.Fatal(err)
}
```

### <a id="localstorage-new"></a>localstorage.New

New constructs local storage rooted at cfg.Root with an optional prefix.

```go
disk, err := localstorage.New(localstorage.Config{
	Root:   "./data",
	Prefix: "sandbox",
})
if err != nil {
	log.Fatal(err)
}
```

### <a id="memorystorage-new"></a>memorystorage.New

New constructs in-memory storage.

```go
disk, err := memorystorage.New(memorystorage.Config{})
if err != nil {
	log.Fatal(err)
}
```

### <a id="onedrivestorage-new"></a>onedrivestorage.New

New prepares a disk using a caller-managed Graph credential.

```go
disk, err := onedrivestorage.New(onedrivestorage.Config{
	DriveID: "document-library-id",
	TokenSource: func(context.Context) (string, error) {
		return os.Getenv("ONEDRIVE_ACCESS_TOKEN"), nil
	},
})
if err != nil {
	log.Fatal(err)
}
```

### <a id="rclonestorage-new"></a>rclonestorage.New

New opens an Rclone remote. All disks in a process share one Rclone configuration. Define the backups remote before opening this disk.

```go
disk, err := rclonestorage.New(rclonestorage.Config{
	Remote: "backups:archive",
})
if err != nil {
	log.Fatal(err)
}
defer disk.(io.Closer).Close()
```

### <a id="redisstorage-new"></a>redisstorage.New

New constructs Redis-backed storage using go-redis.

```go
disk, err := redisstorage.New(redisstorage.Config{
	Addr:   "127.0.0.1:6379",
	Prefix: "scratch",
})
if err != nil {
	log.Fatal(err)
}
defer disk.(io.Closer).Close()
```

### <a id="s3storage-new"></a>s3storage.New

New prepares an S3 disk for an existing bucket. This example uses the default AWS credential chain.

```go
disk, err := s3storage.New(s3storage.Config{
	Bucket: "uploads",
	Region: "us-east-1",
})
if err != nil {
	log.Fatal(err)
}
```

### <a id="sftpstorage-new"></a>sftpstorage.New

New connects to an SFTP server and verifies its host key. Set SFTP_KEY_PATH to your private key file and SFTP_KNOWN_HOSTS to a known_hosts file that contains the server's key.

```go
disk, err := sftpstorage.New(sftpstorage.Config{
	Host:           "files.example.com",
	User:           "backups",
	KeyPath:        os.Getenv("SFTP_KEY_PATH"),
	KnownHostsPath: os.Getenv("SFTP_KNOWN_HOSTS"),
})
if err != nil {
	log.Fatal(err)
}
defer disk.(io.Closer).Close()
```

### <a id="smbstorage-new"></a>smbstorage.New

New opens a signed SMB session. Close the returned disk when it is no longer needed.

```go
disk, err := smbstorage.New(smbstorage.Config{
	Address:  "fileserver.example.com",
	Share:    "backups",
	User:     "storage",
	Password: os.Getenv("SMB_PASSWORD"),
})
if err != nil {
	log.Fatal(err)
}
defer disk.(io.Closer).Close()
```

### <a id="webdavstorage-new"></a>webdavstorage.New

New prepares a WebDAV disk at an existing collection URL.

```go
disk, err := webdavstorage.New(webdavstorage.Config{
	Endpoint: "https://files.example.com/remote.php/dav/files/backups/",
	User:     "backups",
	Password: os.Getenv("WEBDAV_PASSWORD"),
})
if err != nil {
	log.Fatal(err)
}
```

## Rclone Config

### <a id="rclonestorage-localremote"></a>rclonestorage.LocalRemote

LocalRemote defines a local backend configuration.

### <a id="rclonestorage-mustrenderlocal"></a>rclonestorage.MustRenderLocal

MustRenderLocal panics on error.

### <a id="rclonestorage-mustrenders3"></a>rclonestorage.MustRenderS3

MustRenderS3 panics on error.

### <a id="rclonestorage-renderlocal"></a>rclonestorage.RenderLocal

RenderLocal returns ini-formatted rclone config for a local backend.

```go
cfg, err := rclonestorage.RenderLocal(rclonestorage.LocalRemote{Name: "local"})
if err != nil {
	log.Fatal(err)
}
fmt.Print(cfg)
// Output:
// [local]
// type = local
```

### <a id="rclonestorage-renders3"></a>rclonestorage.RenderS3

RenderS3 returns ini-formatted rclone config content for a single S3 remote.

```go
cfg, err := rclonestorage.RenderS3(rclonestorage.S3Remote{
	Name:            "assets",
	Region:          "us-east-1",
	AccessKeyID:     "example-key",
	SecretAccessKey: "example-secret",
})
if err != nil {
	log.Fatal(err)
}

// Show the remote name without logging credentials.
header, _, _ := strings.Cut(cfg, "\n")
fmt.Println(header)
// Output: [assets]
```

### <a id="rclonestorage-s3remote"></a>rclonestorage.S3Remote

S3Remote defines parameters for constructing an rclone S3 remote.
<!-- api:embed:end -->

## Development

```sh
make test                         # Test the root module
make test-examples                # Test the examples module
make test-integration             # Test all driver fixtures with Docker
make test-integration gcs         # Test GCS with its emulator
make test-coverage                # Generate combined coverage
go run ./docs/examplegen/main.go  # Regenerate the runnable examples
go run ./docs/readme/main.go      # Regenerate the API reference
make docs-watch                   # Regenerate docs and examples as code changes
```

Run `go test ./...` in each driver module you change. See `make help` for all
targets, the [test plan](TEST_PLAN.md) for fixture details, and the
[release runbook](scripts/RELEASE.md) for publishing.
