package redis_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	redisstore "github.com/gurpreetsingh/jt-protocol-server/internal/store/redis"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

func manifest(id, device string, names ...string) gateway.AttachmentManifest {
	files := make([]gateway.AttachmentFile, 0, len(names))
	for _, n := range names {
		files = append(files, gateway.AttachmentFile{Name: n, Type: 1, Size: 1024})
	}
	return gateway.AttachmentManifest{
		Device: jtid.CanonicalID(device), Identifier: id,
		AlarmNumber: "A-" + id, Files: files,
	}
}

func TestAManifestCrossesTheProcessBoundary(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)
	ctx := t.Context()

	// The gateway announces; the attachment server, elsewhere, resolves a file
	// by the only thing its connection carries — the filename.
	announcer := redisstore.NewManifests(client, redisstore.ManifestOptions{})
	if err := announcer.Announce(ctx, manifest("TERM01-20260827040000-1", "861234567890123",
		"00_64_6401_1_1.jpg", "00_64_6401_1_2.mp4")); err != nil {
		t.Fatal(err)
	}

	reader := redisstore.NewManifests(client, redisstore.ManifestOptions{})
	got, err := reader.LookupByFile(ctx, "00_64_6401_1_2.mp4")
	if err != nil {
		t.Fatalf("LookupByFile: %v", err)
	}
	if got.Identifier != "TERM01-20260827040000-1" {
		t.Errorf("identifier = %q", got.Identifier)
	}
	if string(got.Device) != "861234567890123" {
		t.Errorf("device = %q", got.Device)
	}
	if len(got.Files) != 2 {
		t.Errorf("files = %d, want 2", len(got.Files))
	}
}

func TestAFileClaimedByTwoAlarmsResolvesToNeither(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)
	ctx := t.Context()

	m := redisstore.NewManifests(client, redisstore.ManifestOptions{})

	// Vendors name attachment files with timestamp-based schemes that carry
	// nothing about the vehicle, so two vehicles can announce the same name
	// inside one window. The attachment connection carries only the name.
	if err := m.Announce(ctx, manifest("A-1", "861111111111111", "video.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := m.Announce(ctx, manifest("B-1", "862222222222222", "video.mp4")); err != nil {
		t.Fatal(err)
	}

	_, err := m.LookupByFile(ctx, "video.mp4")
	if !errors.Is(err, redisstore.ErrAmbiguousFile) {
		t.Fatalf("err = %v, want ErrAmbiguousFile", err)
	}
	// Guessing would attach one vehicle's video to the other vehicle's alarm,
	// which is evidence against the wrong driver.
}

func TestReannouncingTheSameAlarmIsNotAmbiguous(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)
	ctx := t.Context()

	// A terminal that loses signal mid-upload retries the whole alarm.
	m := redisstore.NewManifests(client, redisstore.ManifestOptions{})
	for range 3 {
		if err := m.Announce(ctx, manifest("A-1", "861111111111111", "video.mp4")); err != nil {
			t.Fatal(err)
		}
	}

	got, err := m.LookupByFile(ctx, "video.mp4")
	if err != nil {
		t.Fatalf("a retried announcement poisoned its own filename: %v", err)
	}
	if got.Identifier != "A-1" {
		t.Errorf("identifier = %q", got.Identifier)
	}
}

func TestAManifestExpires(t *testing.T) {
	t.Parallel()
	mr, client := newRedis(t)
	ctx := t.Context()

	// A terminal that announces and then loses signal must not leave a
	// manifest behind holding budget against files that will never arrive.
	m := redisstore.NewManifests(client, redisstore.ManifestOptions{TTL: time.Minute})
	if err := m.Announce(ctx, manifest("A-1", "861111111111111", "video.mp4")); err != nil {
		t.Fatal(err)
	}

	mr.FastForward(2 * time.Minute)

	if _, err := m.LookupByFile(ctx, "video.mp4"); !errors.Is(err, redisstore.ErrNoManifest) {
		t.Fatalf("err = %v, want ErrNoManifest after expiry", err)
	}
}

func TestForgettingAManifestReleasesItsFilenames(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)
	ctx := t.Context()

	m := redisstore.NewManifests(client, redisstore.ManifestOptions{})
	if err := m.Announce(ctx, manifest("A-1", "861111111111111", "video.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := m.Forget(ctx, "A-1"); err != nil {
		t.Fatal(err)
	}

	if _, err := m.LookupByFile(ctx, "video.mp4"); !errors.Is(err, redisstore.ErrNoManifest) {
		t.Errorf("err = %v, want the filename released", err)
	}
	// And the name is free for the next alarm rather than reading as ambiguous.
	if err := m.Announce(ctx, manifest("B-1", "862222222222222", "video.mp4")); err != nil {
		t.Fatal(err)
	}
	got, err := m.LookupByFile(ctx, "video.mp4")
	if err != nil {
		t.Fatalf("the released name did not resolve for a new alarm: %v", err)
	}
	if got.Identifier != "B-1" {
		t.Errorf("identifier = %q, want B-1", got.Identifier)
	}
}

func TestARetriedAnnouncementDoesNotPoisonItsOwnIndex(t *testing.T) {
	t.Parallel()
	mr, client := newRedis(t)
	ctx := t.Context()

	// A terminal retries when its acknowledgement is lost, and the retry can
	// land after the first index entry has expired. Treating that as a second
	// alarm destroys a legitimate upload for a collision that never happened.
	mgr := redisstore.NewManifests(client, redisstore.ManifestOptions{TTL: time.Minute})
	if err := mgr.Announce(ctx, manifest("A-1", "861111111111111", "clip.mp4")); err != nil {
		t.Fatal(err)
	}
	mr.FastForward(90 * time.Second) // the index entry lapses
	if err := mgr.Announce(ctx, manifest("A-1", "861111111111111", "clip.mp4")); err != nil {
		t.Fatal(err)
	}

	got, err := mgr.LookupByFile(ctx, "clip.mp4")
	if err != nil {
		t.Fatalf("the retry poisoned its own filename: %v", err)
	}
	if got.Identifier != "A-1" {
		t.Errorf("identifier = %q, want A-1", got.Identifier)
	}
}

func TestADeviceCannotAnnounceWithoutBound(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)
	ctx := t.Context()

	// Redis here is shared with the session registry and the command router and
	// runs noeviction, so a device announcing in a loop would take the platform
	// down rather than merely wasting its own budget.
	m := redisstore.NewManifests(client, redisstore.ManifestOptions{TTL: time.Minute})

	var lastErr error
	for i := range 40 {
		lastErr = m.Announce(ctx, manifest(
			fmt.Sprintf("FLOOD-%d", i), "861111111111111", fmt.Sprintf("f%d.mp4", i)))
		if lastErr != nil {
			break
		}
	}
	if !errors.Is(lastErr, redisstore.ErrTooManyManifests) {
		t.Fatalf("err = %v, want ErrTooManyManifests", lastErr)
	}

	// A different device is unaffected — the bound is per device, not global.
	if err := m.Announce(ctx, manifest("B-1", "862222222222222", "other.mp4")); err != nil {
		t.Errorf("a second device was refused: %v", err)
	}
}
