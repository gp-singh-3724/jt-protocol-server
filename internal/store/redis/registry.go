// Package redis implements the session registry that command routing depends
// on.
//
// The registry answers one question: which gateway instance holds the socket
// for this device? Every entry is a lease that expires, and the whole thing is
// reconstructible from devices reconnecting — which is what keeps Redis off the
// critical recovery path. Losing it costs a reconnect, not data.
package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// KeyPrefix namespaces every key this package writes, so a shared Redis can be
// scanned and flushed without touching anything else.
const KeyPrefix = "jt:session:"

// Registry is a Redis-backed session registry.
type Registry struct {
	client goredis.UniversalClient
	prefix string
}

// Options configures a Registry.
type Options struct {
	// Addrs is one address for a single node, several for a cluster.
	Addrs []string
	// Password authenticates. Empty for an unauthenticated local instance.
	Password string
	// DB selects the logical database. Ignored in cluster mode.
	DB int
	// Prefix overrides KeyPrefix.
	Prefix string
	// PoolSize bounds connections. At 12,500 sessions per gateway the registry
	// is touched on every inbound frame, so this matters more than it looks.
	PoolSize int
	// DialTimeout, ReadTimeout and WriteTimeout bound every operation. A
	// registry that hangs must degrade the gateway, not stall it.
	DialTimeout  time.Duration
	ReadTimeout  time.Duration
	WriteTimeout time.Duration
}

// DefaultOptions returns timeouts sized so that a slow registry surfaces as an
// error rather than as a stalled session loop.
func DefaultOptions(addrs ...string) Options {
	if len(addrs) == 0 {
		addrs = []string{"127.0.0.1:6379"}
	}
	return Options{
		Addrs:        addrs,
		PoolSize:     64,
		DialTimeout:  2 * time.Second,
		ReadTimeout:  500 * time.Millisecond,
		WriteTimeout: 500 * time.Millisecond,
	}
}

// New connects a Registry.
func New(opts Options) (*Registry, error) {
	if len(opts.Addrs) == 0 {
		return nil, errors.New("redis: at least one address is required")
	}
	d := DefaultOptions()
	if opts.PoolSize <= 0 {
		opts.PoolSize = d.PoolSize
	}
	if opts.DialTimeout <= 0 {
		opts.DialTimeout = d.DialTimeout
	}
	if opts.ReadTimeout <= 0 {
		opts.ReadTimeout = d.ReadTimeout
	}
	if opts.WriteTimeout <= 0 {
		opts.WriteTimeout = d.WriteTimeout
	}
	prefix := opts.Prefix
	if prefix == "" {
		prefix = KeyPrefix
	}

	client := goredis.NewUniversalClient(&goredis.UniversalOptions{
		Addrs:        opts.Addrs,
		Password:     opts.Password,
		DB:           opts.DB,
		PoolSize:     opts.PoolSize,
		DialTimeout:  opts.DialTimeout,
		ReadTimeout:  opts.ReadTimeout,
		WriteTimeout: opts.WriteTimeout,
	})
	return &Registry{client: client, prefix: prefix}, nil
}

// NewWithClient wraps an existing client, which is how tests point this at
// miniredis without a container.
func NewWithClient(client goredis.UniversalClient, prefix string) *Registry {
	if prefix == "" {
		prefix = KeyPrefix
	}
	return &Registry{client: client, prefix: prefix}
}

// Ping verifies connectivity, so a misconfigured address fails at startup
// rather than on the first device to connect.
func (r *Registry) Ping(ctx context.Context) error {
	return r.client.Ping(ctx).Err()
}

// Close releases the connection pool.
func (r *Registry) Close() error { return r.client.Close() }

func (r *Registry) key(device jtid.CanonicalID) string { return r.prefix + string(device) }

// entry is the stored value. It is JSON rather than a hash because the whole
// record is always read or written together, and one round trip beats four.
type entry struct {
	GatewayID   string        `json:"gateway_id"`
	WireID      string        `json:"wire_id"`
	Version     jt808.Version `json:"version"`
	ConnectedAt time.Time     `json:"connected_at"`
}

// Register places or replaces a lease.
//
// A second registration for the same device replaces the first. That happens
// constantly during a rolling deploy — the device reconnects to a new instance
// before the old one has noticed the socket is gone — and last-writer-wins is
// the only resolution that converges without coordination.
func (r *Registry) Register(ctx context.Context, device jtid.CanonicalID, info gateway.SessionInfo, ttl time.Duration) error {
	payload, err := json.Marshal(entry{
		GatewayID:   info.GatewayID,
		WireID:      string(info.WireID),
		Version:     info.Version,
		ConnectedAt: info.ConnectedAt,
	})
	if err != nil {
		return fmt.Errorf("redis: encode session for %s: %w", device, err)
	}
	if err := r.client.Set(ctx, r.key(device), payload, ttl).Err(); err != nil {
		return fmt.Errorf("redis: register %s: %w", device, err)
	}
	return nil
}

// Refresh extends an existing lease without rewriting it.
//
// EXPIRE on a missing key is a no-op rather than an error: a lease that has
// already expired must be re-established by a full registration so that the
// gateway identifier is correct, not silently resurrected with stale contents.
func (r *Registry) Refresh(ctx context.Context, device jtid.CanonicalID, ttl time.Duration) error {
	if err := r.client.Expire(ctx, r.key(device), ttl).Err(); err != nil {
		return fmt.Errorf("redis: refresh %s: %w", device, err)
	}
	return nil
}

// Unregister drops a lease.
func (r *Registry) Unregister(ctx context.Context, device jtid.CanonicalID) error {
	if err := r.client.Del(ctx, r.key(device)).Err(); err != nil {
		return fmt.Errorf("redis: unregister %s: %w", device, err)
	}
	return nil
}

// Lookup resolves a device to the instance holding its connection.
func (r *Registry) Lookup(device jtid.CanonicalID) (gateway.SessionInfo, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return r.LookupContext(ctx, device)
}

// LookupContext is Lookup with a caller-supplied deadline.
func (r *Registry) LookupContext(ctx context.Context, device jtid.CanonicalID) (gateway.SessionInfo, bool) {
	raw, err := r.client.Get(ctx, r.key(device)).Bytes()
	if err != nil {
		return gateway.SessionInfo{}, false
	}
	var e entry
	if err := json.Unmarshal(raw, &e); err != nil {
		return gateway.SessionInfo{}, false
	}
	return gateway.SessionInfo{
		GatewayID:   e.GatewayID,
		WireID:      jtid.DeviceID808(e.WireID),
		Version:     e.Version,
		ConnectedAt: e.ConnectedAt,
	}, true
}

// Len counts live leases.
//
// This scans, so it is a diagnostic rather than something to call per request.
// SCAN is used instead of KEYS because KEYS blocks the server, and blocking a
// registry that 100,000 devices depend on is not an acceptable way to answer a
// dashboard query.
func (r *Registry) Len(ctx context.Context) (int, error) {
	var n int
	iter := r.client.Scan(ctx, 0, r.prefix+"*", 512).Iterator()
	for iter.Next(ctx) {
		n++
	}
	return n, iter.Err()
}

// Devices lists live device identities, up to limit. Zero means no limit.
func (r *Registry) Devices(ctx context.Context, limit int) ([]jtid.CanonicalID, error) {
	var out []jtid.CanonicalID
	iter := r.client.Scan(ctx, 0, r.prefix+"*", 512).Iterator()
	for iter.Next(ctx) {
		out = append(out, jtid.CanonicalID(iter.Val()[len(r.prefix):]))
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, iter.Err()
}
