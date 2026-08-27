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

// ResultPrefix namespaces the per-issuer result streams.
const ResultPrefix = "jt:cmdres:"

// Results carries command outcomes back from the gateway that executed a
// command to the instance that issued it.
//
// The command stream runs one way — an issuer routes to whichever gateway holds
// the socket — and until this existed nothing came back. A gateway would
// deliver a command, the terminal would execute it, and the issuing API would
// wait out its deadline and report a timeout for something that worked. That is
// the worst shape of failure available: the fleet does the thing and the
// operator is told it did not.
//
// Addressed to the issuer rather than broadcast, so an API instance reads only
// the results of commands it is actually waiting on.
type Results struct {
	client goredis.UniversalClient
	prefix string
	maxLen int64
	block  time.Duration
}

// ResultOptions configures a Results.
type ResultOptions struct {
	Prefix string
	MaxLen int64
	// BlockFor bounds one read. Shorter means faster shutdown; longer means
	// fewer round trips on an idle instance.
	BlockFor time.Duration
}

// NewResults wraps a client as a result channel.
func NewResults(client goredis.UniversalClient, opts ResultOptions) *Results {
	if opts.Prefix == "" {
		opts.Prefix = ResultPrefix
	}
	if opts.MaxLen <= 0 {
		opts.MaxLen = 4096
	}
	if opts.BlockFor <= 0 {
		opts.BlockFor = 2 * time.Second
	}
	return &Results{client: client, prefix: opts.Prefix, maxLen: opts.MaxLen, block: opts.BlockFor}
}

func (r *Results) stream(issuer string) string { return r.prefix + issuer }

// outcome is one result on the wire.
//
// The response body travels encoded rather than as a decoded value, for the
// same reason a command does: this crosses a process boundary, and the
// identifier is what says how to read the bytes.
type outcome struct {
	Kind      string `json:"kind"` // "sent" or "complete"
	CommandID string `json:"command_id"`
	Device    string `json:"device"`
	Serial    uint16 `json:"serial"`
	Epoch     uint32 `json:"epoch"`
	Result    uint8  `json:"result"`
	MsgID     uint16 `json:"msg_id,omitempty"`
	Body      []byte `json:"body,omitempty"`
	Answers   uint16 `json:"answers,omitempty"`
}

func (r *Results) publish(ctx context.Context, issuer string, o outcome) error {
	if issuer == "" {
		// Nothing issued this through a router — a locally dispatched command,
		// or one from an instance that has since gone. Dropping is correct:
		// there is nobody to tell.
		return nil
	}
	raw, err := json.Marshal(o)
	if err != nil {
		return fmt.Errorf("redis: encode command result: %w", err)
	}
	if err := r.client.XAdd(ctx, &goredis.XAddArgs{
		Stream: r.stream(issuer),
		MaxLen: r.maxLen,
		Approx: true,
		Values: map[string]any{"res": raw},
	}).Err(); err != nil {
		return fmt.Errorf("redis: report to %s: %w", issuer, err)
	}
	return nil
}

// Sender reports command progress for one gateway instance.
//
// It implements gateway.CommandSink, which is how the gateway reaches it
// without importing this package.
type Sender struct {
	results *Results
	// issuerFor resolves which instance is waiting on an outcome. The gateway
	// learns it from the routed command itself; the device is the fallback for
	// replies that name no command.
	issuerFor func(commandID, device string) string
}

// NewSender returns a CommandSink that reports over Redis.
func (r *Results) NewSender(issuerFor func(commandID, device string) string) *Sender {
	return &Sender{results: r, issuerFor: issuerFor}
}

// Sent implements gateway.CommandSink.
func (s *Sender) Sent(ctx context.Context, ev gateway.CommandSent) {
	_ = s.results.publish(ctx, s.issuerFor(ev.CommandID, string(ev.Device)), outcome{
		Kind: "sent", CommandID: ev.CommandID, Device: string(ev.Device),
		Serial: ev.Serial, Epoch: ev.Epoch,
	})
}

// Complete implements gateway.CommandSink.
func (s *Sender) Complete(ctx context.Context, res gateway.CommandResult) {
	o := outcome{
		Kind: "complete", CommandID: res.CommandID, Device: string(res.Device),
		Serial: res.Serial, Epoch: res.Epoch, Result: res.Result,
		Answers: uint16(res.AnswersMsgID),
	}
	if res.Response != nil {
		body, err := res.Response.AppendBody(nil, jt808.Options{Version: jt808.Version2019})
		if err == nil {
			o.MsgID = uint16(res.Response.MsgID())
			o.Body = body
		}
	}
	_ = s.results.publish(ctx, s.issuerFor(res.CommandID, string(res.Device)), o)
}

// Consume delivers results addressed to this instance until ctx is cancelled.
//
// The starting position is resolved once to a concrete entry, for the same
// reason the command consumer does it: reading from "$" every iteration skips
// anything written between two blocking reads, and a dropped result is a
// command that reports a timeout it did not have.
//
// It starts at the stream's current end rather than replaying history, so a
// result produced while its issuer was restarting is lost and that command
// times out. That is the right trade: the alternative replays every historical
// outcome on every restart, and an issuer that was down is an issuer whose
// caller has already gone.
func (r *Results) Consume(ctx context.Context, issuer string, handle func(gateway.CommandSent, gateway.CommandResult, bool)) error {
	stream := r.stream(issuer)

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
			Block:   r.block,
		}).Result()
		if err != nil {
			if errors.Is(err, goredis.Nil) || ctx.Err() != nil {
				continue
			}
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
				sent, done, isComplete, ok := decodeOutcome(msg)
				if !ok {
					continue
				}
				handle(sent, done, isComplete)
			}
		}
	}
}

func decodeOutcome(msg goredis.XMessage) (gateway.CommandSent, gateway.CommandResult, bool, bool) {
	raw, ok := msg.Values["res"].(string)
	if !ok {
		return gateway.CommandSent{}, gateway.CommandResult{}, false, false
	}
	var o outcome
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return gateway.CommandSent{}, gateway.CommandResult{}, false, false
	}

	if o.Kind == "sent" {
		return gateway.CommandSent{
			CommandID: o.CommandID, Device: jtid.CanonicalID(o.Device),
			Serial: o.Serial, Epoch: o.Epoch,
		}, gateway.CommandResult{}, false, true
	}

	out := gateway.CommandResult{
		CommandID: o.CommandID, Device: jtid.CanonicalID(o.Device),
		Serial: o.Serial, Epoch: o.Epoch, Result: o.Result,
		AnswersMsgID: jt808.MsgID(o.Answers),
	}
	// A body that no longer decodes is dropped rather than failing the result:
	// the outcome is the thing the caller is waiting for, and an answer it
	// cannot read is better than a timeout.
	if len(o.Body) > 0 {
		if body, ok := jt808.NewBody(jt808.MsgID(o.MsgID)); ok {
			c := jt808.NewCursor(o.Body)
			if err := body.DecodeBody(c, jt808.Options{Version: jt808.Version2019}); err == nil && c.Err() == nil {
				out.Response = body
			}
		}
	}
	return gateway.CommandSent{}, out, true, true
}

// Cleanup removes an instance's result stream on clean shutdown.
func (r *Results) Cleanup(ctx context.Context, issuer string) error {
	if err := r.client.Del(ctx, r.stream(issuer)).Err(); err != nil {
		return fmt.Errorf("redis: cleanup results for %s: %w", issuer, err)
	}
	return nil
}
