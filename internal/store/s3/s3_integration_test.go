//go:build integration

// These tests need an S3-compatible endpoint. MinIO in the local stack serves;
// nothing here is AWS-specific.
package s3_test

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	s3store "github.com/gurpreetsingh/jt-protocol-server/internal/store/s3"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

func newStore(t *testing.T) *s3store.Store {
	t.Helper()
	endpoint := os.Getenv("JT_TEST_S3")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:9002"
	}
	opts := s3store.DefaultOptions("jt-test")
	opts.Endpoint = endpoint

	ctx := context.Background()
	store, err := s3store.New(ctx, opts)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := store.EnsureBucket(ctx); err != nil {
		t.Skipf("no S3-compatible endpoint at %s: %v", endpoint, err)
	}
	return store
}

func TestPutGetList(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	key := blob.Key(blob.KindSnapshot, jtid.CanonicalID("861234567890123"),
		time.Now().UTC(), "integration-test.jpg")
	payload := strings.Repeat("x", 4096)

	obj, err := store.Put(ctx, key, strings.NewReader(payload), map[string]string{"device": "861234567890123"})
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if obj.Size != int64(len(payload)) {
		t.Errorf("Size = %d, want %d", obj.Size, len(payload))
	}
	t.Cleanup(func() { _ = store.Delete(context.Background(), key) })

	rc, _, err := store.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = rc.Close() }()
	got, _ := io.ReadAll(rc)
	if string(got) != payload {
		t.Error("stored bytes do not match")
	}

	objects, err := store.List(ctx, "snapshots/", 100)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(objects) == 0 {
		t.Error("List returned nothing under the snapshots prefix")
	}
}

func TestMissingKeyIsNotFound(t *testing.T) {
	store := newStore(t)
	if _, err := store.Stat(context.Background(), "snapshots/does/not/exist.jpg"); err == nil {
		t.Error("Stat of an absent key succeeded")
	}
}

// TestPresignServesWithoutProxying pins the delivery decision: evidence reaches
// a browser through a time-limited URL rather than through the API, so a video
// clip never lands on the API's egress bill or in its memory.
func TestPresignServesWithoutProxying(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()

	key := "snapshots/presign-test.jpg"
	if _, err := store.Put(ctx, key, strings.NewReader("data"), nil); err != nil {
		t.Fatalf("Put: %v", err)
	}
	t.Cleanup(func() { _ = store.Delete(context.Background(), key) })

	url, err := store.PresignGet(ctx, key, 5*time.Minute)
	if err != nil {
		t.Fatalf("PresignGet: %v", err)
	}
	if !strings.Contains(url, key) {
		t.Errorf("presigned URL does not reference the key: %s", url)
	}
}
