package blob_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
)

func TestDirContainsAKeyThatTriesToEscape(t *testing.T) {
	t.Parallel()

	// Keys reach this store from device-supplied filenames, so traversal is an
	// expected input rather than an anomaly.
	//
	// The store neutralises it rather than refusing it: a key is rooted before
	// it is joined, so "../../etc/passwd" becomes "etc/passwd" inside the
	// store. Refusing would be defensible too, and would mean a device with an
	// odd filename convention silently losing uploads. What must never happen
	// is a write outside the root, which is what this checks.
	root := t.TempDir()
	outside := filepath.Join(root, "..", "escaped")
	d, err := blob.NewDir(filepath.Join(root, "store"), nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{"../escaped", "a/../../escaped", "/../escaped", "../../../escaped"} {
		if _, err := d.Put(t.Context(), key, strings.NewReader("x"), nil); err != nil {
			continue // refusing is also acceptable
		}
		if _, err := os.Stat(outside); err == nil {
			t.Fatalf("Put(%q) wrote outside the store root", key)
		}
	}
}

func TestDirRoundTripsContent(t *testing.T) {
	t.Parallel()

	d, err := blob.NewDir(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	obj, err := d.Put(ctx, "a/b/c", strings.NewReader("hello"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if obj.Size != 5 {
		t.Errorf("Size = %d, want 5", obj.Size)
	}

	rc, _, err := d.Get(ctx, "a/b/c")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "hello" {
		t.Errorf("content = %q, want hello", got)
	}
}

func TestDirReportsAMissingObjectAsNotFound(t *testing.T) {
	t.Parallel()

	d, err := blob.NewDir(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(t.Context(), "absent"); !errors.Is(err, blob.ErrNotFound) {
		t.Errorf("Stat of a missing key = %v, want ErrNotFound", err)
	}
}

func TestDirKeepsMetadataAcrossStatGetAndList(t *testing.T) {
	t.Parallel()

	d, err := blob.NewDir(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	meta := map[string]string{"version": "2.4.0", "manufacturer": "IKIO"}

	if _, err := d.Put(ctx, "firmware/abc", strings.NewReader("image"), meta); err != nil {
		t.Fatal(err)
	}

	// Metadata that survives only the Put response is metadata that is lost:
	// a firmware image whose version and manufacturer are gone cannot be
	// safely sent to anything.
	got, err := d.Stat(ctx, "firmware/abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta["version"] != "2.4.0" || got.Meta["manufacturer"] != "IKIO" {
		t.Errorf("Stat metadata = %v, want %v", got.Meta, meta)
	}

	rc, obj, err := d.Get(ctx, "firmware/abc")
	if err != nil {
		t.Fatal(err)
	}
	_ = rc.Close()
	if obj.Meta["version"] != "2.4.0" {
		t.Errorf("Get metadata = %v, want %v", obj.Meta, meta)
	}

	objs, err := d.List(ctx, "firmware/", 10)
	if err != nil {
		t.Fatal(err)
	}
	// The sidecar is an implementation detail and must not appear as an object.
	if len(objs) != 1 {
		t.Fatalf("List returned %d objects, want 1: %+v", len(objs), objs)
	}
	if objs[0].Meta["manufacturer"] != "IKIO" {
		t.Errorf("List metadata = %v, want %v", objs[0].Meta, meta)
	}
}

func TestDirDeleteRemovesTheSidecarToo(t *testing.T) {
	t.Parallel()

	d, err := blob.NewDir(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()

	if _, err := d.Put(ctx, "k", strings.NewReader("one"), map[string]string{"a": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := d.Delete(ctx, "k"); err != nil {
		t.Fatal(err)
	}
	// A new object at the same key must not inherit the deleted one's
	// attributes.
	if _, err := d.Put(ctx, "k", strings.NewReader("two"), nil); err != nil {
		t.Fatal(err)
	}
	got, err := d.Stat(ctx, "k")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Meta) != 0 {
		t.Errorf("metadata = %v, want none after delete and re-put", got.Meta)
	}
}
