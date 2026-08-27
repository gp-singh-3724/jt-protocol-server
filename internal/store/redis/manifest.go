package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
)

// ManifestPrefix namespaces attachment manifests.
const ManifestPrefix = "jt:attach:"

// ErrNoManifest means nothing announced this alarm.
var ErrNoManifest = errors.New("redis: no manifest for this alarm")

// Manifests carries attachment manifests from the gateway that received the
// announcement to the attachment server that receives the files.
//
// They are different processes and, at fleet scale, different machines: a
// terminal announces on its control connection and then opens a second
// connection to whichever attachment server the platform named. Neither end
// knows the other, so the manifest goes through the one thing both can reach.
//
// Redis rather than Kafka, because a manifest is short-lived keyed state that
// is read once, not an event stream — the same shape as the session registry.
// It expires on its own, which matters: a terminal that announces and then
// loses signal must not leave a manifest behind, and the attachment server's
// own budget is already reserved against it.
type Manifests struct {
	client goredis.UniversalClient
	prefix string
	ttl    time.Duration
}

// ManifestOptions configures a Manifests.
type ManifestOptions struct {
	Prefix string
	// TTL bounds how long the platform will wait for the files. It must exceed
	// the attachment server's own session timeout, or a manifest can expire
	// while an upload it authorised is still in progress.
	TTL time.Duration
}

// NewManifests wraps a client as a manifest store.
func NewManifests(client goredis.UniversalClient, opts ManifestOptions) *Manifests {
	if opts.Prefix == "" {
		opts.Prefix = ManifestPrefix
	}
	if opts.TTL <= 0 {
		opts.TTL = 10 * time.Minute
	}
	return &Manifests{client: client, prefix: opts.Prefix, ttl: opts.TTL}
}

func (m *Manifests) key(identifier string) string { return m.prefix + identifier }

// ambiguous marks a filename claimed by more than one alarm.
//
// Terminals name attachment files with vendor-specific schemes, several of
// which are timestamp-based and carry nothing about the vehicle. Two vehicles
// can therefore announce the same filename within one TTL window, and the
// attachment connection carries only the name — so resolving it by name is the
// only reading available and it is not always unique.
//
// When it is not, both resolutions fail rather than one of them guessing. The
// alternative is attaching one vehicle's video to another vehicle's alarm,
// which is the same class of mistake as truncating an IMEI to twelve digits and
// has the same consequence: evidence against the wrong driver.
const ambiguous = "\x00ambiguous"

// fileKey indexes a declared filename onto the alarm that declared it.
func (m *Manifests) fileKey(name string) string { return m.prefix + "file:" + name }

// ErrTooManyManifests means a device has more alarms outstanding than the
// platform will hold for it.
var ErrTooManyManifests = errors.New("redis: too many outstanding manifests for this device")

// maxLiveManifestsPerDevice bounds what one terminal can reserve.
//
// Redis here is shared with the session registry and the command router and is
// configured noeviction, so a device that announces in a loop would take the
// whole platform down with it rather than merely wasting its own budget. Twenty
// outstanding alarms is far beyond anything a working device produces inside
// one manifest TTL.
const maxLiveManifestsPerDevice = 20

// deviceKey counts live manifests per device.
func (m *Manifests) deviceKey(device string) string { return m.prefix + "dev:" + device }

// Announce implements gateway.AttachmentAnnouncer.
func (m *Manifests) Announce(ctx context.Context, manifest gateway.AttachmentManifest) error {
	if manifest.Identifier == "" {
		return errors.New("redis: cannot announce a manifest with no alarm identifier")
	}

	// Count this device's live alarms before writing anything. The counter
	// expires on its own, so a device that stops announcing recovers its
	// allowance without anything having to clean up after it.
	if device := string(manifest.Device); device != "" {
		key := m.deviceKey(device)
		n, err := m.client.Incr(ctx, key).Result()
		if err != nil {
			return fmt.Errorf("redis: count manifests for %s: %w", device, err)
		}
		if n == 1 {
			m.client.Expire(ctx, key, m.ttl)
		}
		if n > maxLiveManifestsPerDevice {
			return fmt.Errorf("%w: %d outstanding", ErrTooManyManifests, n)
		}
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("redis: encode manifest: %w", err)
	}
	// Set unconditionally rather than only-if-absent: a terminal that retries
	// an alarm re-announces it, and the newer manifest is the right one.
	if err := m.client.Set(ctx, m.key(manifest.Identifier), raw, m.ttl).Err(); err != nil {
		return fmt.Errorf("redis: announce %s: %w", manifest.Identifier, err)
	}

	// Index the declared filenames, because the attachment connection carries
	// nothing else to match on.
	for _, f := range manifest.Files {
		key := m.fileKey(f.Name)
		ok, err := m.client.SetNX(ctx, key, manifest.Identifier, m.ttl).Result()
		if err != nil {
			return fmt.Errorf("redis: index %s: %w", f.Name, err)
		}
		if ok {
			continue
		}
		// Something already claims this name. Re-announcing the same alarm is
		// ordinary — a terminal retries when its acknowledgement is lost — and
		// must not be treated as a collision.
		existing, err := m.client.Get(ctx, key).Result()
		switch {
		case err == nil && existing == manifest.Identifier:
			// Our own entry. Refresh its window and move on.
			m.client.Expire(ctx, key, m.ttl)
			continue
		case errors.Is(err, goredis.Nil):
			// It expired between the SetNX and the Get. Claim it: there is no
			// other alarm, only a race with the TTL.
			if err := m.client.Set(ctx, key, manifest.Identifier, m.ttl).Err(); err != nil {
				return fmt.Errorf("redis: index %s: %w", f.Name, err)
			}
			continue
		case err != nil:
			// A transient Redis failure is not evidence of a second alarm.
			// Poisoning on it would destroy a legitimate upload for the sake
			// of a collision that may not exist.
			return fmt.Errorf("redis: read index %s: %w", f.Name, err)
		}

		// Two different alarms, one name. Poison it so neither resolves.
		if err := m.client.Set(ctx, key, ambiguous, m.ttl).Err(); err != nil {
			return fmt.Errorf("redis: mark %s ambiguous: %w", f.Name, err)
		}
	}
	return nil
}

// ErrAmbiguousFile means more than one live alarm declared this filename, so
// the file cannot be attributed to either.
var ErrAmbiguousFile = errors.New("redis: more than one alarm declared this filename")

// LookupByFile finds the manifest that declared a filename.
func (m *Manifests) LookupByFile(ctx context.Context, name string) (gateway.AttachmentManifest, error) {
	id, err := m.client.Get(ctx, m.fileKey(name)).Result()
	if errors.Is(err, goredis.Nil) {
		return gateway.AttachmentManifest{}, fmt.Errorf("%w: file %s", ErrNoManifest, name)
	}
	if err != nil {
		return gateway.AttachmentManifest{}, fmt.Errorf("redis: lookup file %s: %w", name, err)
	}
	if id == ambiguous {
		return gateway.AttachmentManifest{}, fmt.Errorf("%w: %s", ErrAmbiguousFile, name)
	}
	return m.Lookup(ctx, id)
}

// Lookup returns the manifest for an alarm, if one was announced.
func (m *Manifests) Lookup(ctx context.Context, identifier string) (gateway.AttachmentManifest, error) {
	raw, err := m.client.Get(ctx, m.key(identifier)).Bytes()
	if errors.Is(err, goredis.Nil) {
		return gateway.AttachmentManifest{}, fmt.Errorf("%w: %s", ErrNoManifest, identifier)
	}
	if err != nil {
		return gateway.AttachmentManifest{}, fmt.Errorf("redis: lookup %s: %w", identifier, err)
	}
	var out gateway.AttachmentManifest
	if err := json.Unmarshal(raw, &out); err != nil {
		return gateway.AttachmentManifest{}, fmt.Errorf("redis: decode manifest: %w", err)
	}
	return out, nil
}

// Forget removes a manifest once its files have arrived, so the budget it
// reserved is released before the TTL would have done it.
func (m *Manifests) Forget(ctx context.Context, identifier string) error {
	manifest, err := m.Lookup(ctx, identifier)
	if err != nil && !errors.Is(err, ErrNoManifest) {
		return err
	}
	keys := make([]string, 0, len(manifest.Files)+1)
	keys = append(keys, m.key(identifier))
	for _, f := range manifest.Files {
		keys = append(keys, m.fileKey(f.Name))
	}
	if err := m.client.Del(ctx, keys...).Err(); err != nil {
		return fmt.Errorf("redis: forget %s: %w", identifier, err)
	}
	return nil
}
