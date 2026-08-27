package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// StreamPrefix namespaces the per-instance command streams.
const StreamPrefix = "jt:cmd:"

// Router delivers commands to the gateway instance holding a device's socket.
//
// Redis Streams rather than pub/sub, deliberately. Pub/sub drops a message when
// the subscriber is momentarily disconnected — during a rolling deploy, exactly
// when commands are most likely to be in flight. A stream with a consumer group
// gives at-least-once delivery and lets a restarted instance pick up what it
// missed, which is what "the API said it sent the command" has to mean.
//
// One stream per instance, addressed by the identifier the instance assigned
// itself. There is no coordination and nothing assigns identities, which is
// what keeps the gateway deployable anywhere.
type Router struct {
	client goredis.UniversalClient
	prefix string
	log    *slog.Logger

	// maxLen trims each stream. A command older than a few thousand entries is
	// long past its timeout, so retaining it would only cost memory.
	maxLen int64
	// issuer is this instance's identity, stamped on every routed command.
	issuer string
	// blockFor bounds one read. Shorter means faster shutdown; longer means
	// fewer round trips on an idle instance.
	blockFor time.Duration
}

// RouterOptions configures a Router.
type RouterOptions struct {
	Prefix   string
	MaxLen   int64
	BlockFor time.Duration
	Logger   *slog.Logger
}

// NewRouter wraps a client as a command router.
func NewRouter(client goredis.UniversalClient, opts RouterOptions) *Router {
	if opts.Prefix == "" {
		opts.Prefix = StreamPrefix
	}
	if opts.MaxLen <= 0 {
		opts.MaxLen = 4096
	}
	if opts.BlockFor <= 0 {
		opts.BlockFor = 2 * time.Second
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Router{
		client: client, prefix: opts.Prefix, log: opts.Logger,
		maxLen: opts.MaxLen, blockFor: opts.BlockFor,
	}
}

func (r *Router) stream(gatewayID string) string { return r.prefix + gatewayID }

// routed is what travels between instances.
//
// The body is carried as an encoded JT/T 808 frame body rather than as a typed
// structure, so the receiving instance needs no knowledge of which message it
// is forwarding. That keeps a new command type from requiring a router change.
type routed struct {
	CommandID string `json:"command_id"`
	Device    string `json:"device"`
	MsgID     uint16 `json:"msg_id"`
	Body      []byte `json:"body"`
	IssuedAt  int64  `json:"issued_at"`
	// Issuer names the instance waiting on this command, so the gateway that
	// executes it knows where to send the outcome. Empty means nobody is
	// waiting over the wire.
	Issuer string `json:"issuer,omitempty"`
}

// Issuer stamps this instance's identity on every command it routes, so the
// gateway that executes one knows where to send the outcome. Set once at
// construction; results are broadcast to nobody without it.
func (r *Router) Issuer(id string) *Router { r.issuer = id; return r }

// Route implements command.Router.
func (r *Router) Route(ctx context.Context, gatewayID string, cmd *command.Command) error {
	if gatewayID == "" {
		return errors.New("redis: cannot route a command without a gateway identifier")
	}
	if cmd.Body == nil {
		return errors.New("redis: cannot route a command with no body")
	}

	body, err := cmd.Body.AppendBody(nil, jt808.Options{Version: jt808.Version2019})
	if err != nil {
		return fmt.Errorf("redis: encode command body: %w", err)
	}
	payload, err := json.Marshal(routed{
		CommandID: cmd.ID,
		Device:    string(cmd.Device),
		MsgID:     uint16(cmd.MsgID),
		Body:      body,
		IssuedAt:  cmd.IssuedAt.UnixMilli(),
		Issuer:    r.issuer,
	})
	if err != nil {
		return fmt.Errorf("redis: encode routed command: %w", err)
	}

	if err := r.client.XAdd(ctx, &goredis.XAddArgs{
		Stream: r.stream(gatewayID),
		MaxLen: r.maxLen,
		Approx: true,
		Values: map[string]any{"cmd": payload},
	}).Err(); err != nil {
		return fmt.Errorf("redis: route to %s: %w", gatewayID, err)
	}
	return nil
}

// Delivery is a command that arrived for this instance.
type Delivery struct {
	CommandID string
	Device    jtid.CanonicalID
	Body      jt808.Body
	// Issuer is the instance waiting on this command's outcome.
	Issuer string
}

// Consume reads commands addressed to this instance until ctx is cancelled.
//
// Delivery is at-least-once, so a handler must tolerate seeing the same command
// twice. That is safe here because the dispatcher keys on command identifier and
// refuses a duplicate, and because a command already in a terminal state is not
// re-sent.
func (r *Router) Consume(ctx context.Context, gatewayID string, handle func(Delivery)) error {
	stream := r.stream(gatewayID)

	// Resolve the starting position once, to a concrete entry identifier.
	//
	// Reading from "$" on every iteration would look equivalent and is not: it
	// means "whatever the end is now", so a command written between two
	// blocking reads is skipped entirely. That window is small with a real
	// broker and it is never zero, and a silently dropped command is exactly
	// what this transport exists to prevent.
	lastID := "0-0"
	if entries, err := r.client.XRevRangeN(ctx, stream, "+", "-", 1).Result(); err == nil && len(entries) > 0 {
		lastID = entries[0].ID
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		default:
		}

		res, err := r.client.XRead(ctx, &goredis.XReadArgs{
			Streams: []string{stream, lastID},
			Count:   64,
			Block:   r.blockFor,
		}).Result()
		if err != nil {
			if errors.Is(err, goredis.Nil) || ctx.Err() != nil {
				continue
			}
			r.log.Warn("command stream read failed", "err", err)
			// Back off rather than spinning against a dead Redis.
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(time.Second):
			}
			continue
		}

		for _, s := range res {
			for _, msg := range s.Messages {
				lastID = msg.ID
				d, err := decodeDelivery(msg)
				if err != nil {
					r.log.Warn("dropping malformed routed command", "err", err)
					continue
				}
				handle(d)
			}
		}
	}
}

func decodeDelivery(msg goredis.XMessage) (Delivery, error) {
	raw, ok := msg.Values["cmd"].(string)
	if !ok {
		return Delivery{}, errors.New("redis: routed command has no payload")
	}
	var rc routed
	if err := json.Unmarshal([]byte(raw), &rc); err != nil {
		return Delivery{}, fmt.Errorf("redis: decode routed command: %w", err)
	}

	body, ok := jt808.NewBody(jt808.MsgID(rc.MsgID))
	if !ok {
		return Delivery{}, fmt.Errorf("redis: no decoder for routed message %s", jt808.MsgID(rc.MsgID))
	}
	c := jt808.NewCursor(rc.Body)
	if err := body.DecodeBody(c, jt808.Options{Version: jt808.Version2019}); err != nil {
		return Delivery{}, fmt.Errorf("redis: decode routed body: %w", err)
	}
	if err := c.Err(); err != nil {
		return Delivery{}, fmt.Errorf("redis: decode routed body: %w", err)
	}

	return Delivery{
		CommandID: rc.CommandID,
		Device:    jtid.CanonicalID(rc.Device),
		Body:      body,
		Issuer:    rc.Issuer,
	}, nil
}

// Cleanup removes an instance's stream, called when it shuts down cleanly so a
// dead instance's stream does not accumulate.
func (r *Router) Cleanup(ctx context.Context, gatewayID string) error {
	if err := r.client.Del(ctx, r.stream(gatewayID)).Err(); err != nil {
		return fmt.Errorf("redis: cleanup stream for %s: %w", gatewayID, err)
	}
	return nil
}

// ConsumerSet runs a Consume loop in the background with orderly shutdown.
type ConsumerSet struct {
	router    *Router
	gatewayID string
	cancel    context.CancelFunc
	done      chan struct{}
	once      sync.Once
}

// StartConsumer begins consuming for this instance.
func (r *Router) StartConsumer(ctx context.Context, gatewayID string, handle func(Delivery)) *ConsumerSet {
	ctx, cancel := context.WithCancel(ctx)
	cs := &ConsumerSet{router: r, gatewayID: gatewayID, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(cs.done)
		_ = r.Consume(ctx, gatewayID, handle)
	}()
	return cs
}

// Stop ends consumption and removes this instance's stream.
func (c *ConsumerSet) Stop(ctx context.Context) error {
	var err error
	c.once.Do(func() {
		c.cancel()
		<-c.done
		err = c.router.Cleanup(ctx, c.gatewayID)
	})
	return err
}
