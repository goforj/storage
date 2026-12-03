//go:build ignore
// +build ignore

package main

import (
	"strings"
	"testing"
)

// TestRenderAPIKeepsLinksReadable checks index labels, ordering, and reference links.
func TestRenderAPIKeepsLinksReadable(t *testing.T) {
	funcs := []*FuncDoc{
		{DisplayName: "Storage.Get", Anchor: "storage-get", Group: "Files"},
		{DisplayName: "Storage.List", Anchor: "storage-list", Group: "Directories"},
		{DisplayName: "s3storage.Config", Anchor: "s3storage-config", Group: "Driver Config"},
		{DisplayName: "localstorage.New", Anchor: "localstorage-new", Group: "Driver Constructors"},
		{DisplayName: "Config.DriverName", Anchor: "config-drivername", Group: "Driver Config"},
		{DisplayName: "rclonestorage.RenderLocal", Anchor: "rclonestorage-renderlocal", Group: "Rclone Config"},
		{DisplayName: "Custom", Anchor: "custom", Group: "Other Topic"},
	}
	for _, fn := range funcs {
		fn.Examples = []Example{{Code: "fmt.Println(1)"}}
	}
	godocOnly := &FuncDoc{DisplayName: "DriverFactory", Anchor: "driverfactory", Group: "GoDoc"}
	page := renderAPI(append(funcs, godocOnly))
	if strings.Contains(page, godocOnly.Anchor) || strings.Contains(page, godocOnly.DisplayName) {
		t.Fatal("GoDoc-only entries should be omitted from the README")
	}
	index, reference, ok := strings.Cut(page, "\n\n\n")
	if !ok {
		t.Fatal("API index is missing its reference sections")
	}
	previous := -1
	for _, row := range []string{
		"**Files** | [Get](#storage-get)",
		"**Directories** | [List](#storage-list)",
		"**Driver Config** | [Config.DriverName](#config-drivername) · [s3](#s3storage-config)",
		"**Driver Constructors** | [local](#localstorage-new)",
		"**Rclone Config** | [RenderLocal](#rclonestorage-renderlocal)",
		"**Other Topic** | [Custom](#custom)",
	} {
		position := strings.Index(index, row)
		if position <= previous {
			t.Fatalf("missing or out-of-order index row %q", row)
		}
		previous = position
	}
	if !strings.Contains(reference, "<a id=\"core\"></a>\n\n## Files") {
		t.Fatal("the existing Core link should still reach the file API")
	}
	for _, fn := range funcs {
		if !strings.Contains(reference, "### <a id=\""+fn.Anchor+"\"></a>"+fn.DisplayName+"\n") {
			t.Fatalf("missing reference heading for %s", fn.DisplayName)
		}
	}
}

// TestValidateAPI checks that entries need a topic group and description.
func TestValidateAPI(t *testing.T) {
	const description = "Build constructs a disk."
	for _, tt := range []struct {
		name string
		doc  FuncDoc
		want string
	}{
		{"complete", FuncDoc{DisplayName: "Build", Group: "Construction", Description: description}, ""},
		{"no group", FuncDoc{DisplayName: "Build", Description: description}, "Build needs a topic group"},
		{"catch-all group", FuncDoc{DisplayName: "Build", Group: "Other", Description: description}, "Build needs a topic group"},
		{"no description", FuncDoc{DisplayName: "Build", Group: "Construction"}, "Build needs a description"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateAPI([]*FuncDoc{&tt.doc})
			if tt.want == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("validateAPI error = %v, want %q", err, tt.want)
			}
		})
	}
}
