// Package kafka carries decoded domain events between the gateway and
// everything that consumes them.
//
// There is deliberately no EventBus abstraction over this. Kafka is not being
// swapped, and hiding it behind a generic interface would cost the partitions,
// headers and consumer groups that make it worth using. What is abstracted is
// the narrow Sink the publisher needs, which is what lets tests run against an
// in-memory implementation.
package kafka

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
)

// Options configures a Sink.
type Options struct {
	// Brokers is the seed broker list.
	Brokers []string
	// ClientID identifies this producer in broker logs.
	ClientID string
	// MaxBufferedRecords bounds what the client holds before Produce blocks.
	// The publisher above it is already bounded and sheds by priority, so this
	// is the second line of defence rather than the first.
	MaxBufferedRecords int
	// ProduceTimeout bounds one publish.
	ProduceTimeout time.Duration
	// RequiredAcks selects durability. All replicas is the default: an alarm
	// that was acknowledged to a device and then lost in a broker failover is
	// exactly the event that must not go missing.
	RequireAllAcks bool
	// Compression enables snappy, which roughly halves the wire volume of
	// protobuf telemetry for a few percent of CPU.
	Compression bool
}

// DefaultOptions returns a durable, bounded producer.
func DefaultOptions(brokers ...string) Options {
	if len(brokers) == 0 {
		brokers = []string{"127.0.0.1:9092"}
	}
	return Options{
		Brokers:            brokers,
		ClientID:           "jt-gateway",
		MaxBufferedRecords: 10000,
		ProduceTimeout:     5 * time.Second,
		RequireAllAcks:     true,
		Compression:        true,
	}
}

// Sink publishes events to Kafka.
type Sink struct {
	client  *kgo.Client
	timeout time.Duration
}

// NewSink connects a producer.
func NewSink(opts Options) (*Sink, error) {
	if len(opts.Brokers) == 0 {
		return nil, errors.New("kafka: at least one broker is required")
	}
	d := DefaultOptions()
	if opts.MaxBufferedRecords <= 0 {
		opts.MaxBufferedRecords = d.MaxBufferedRecords
	}
	if opts.ProduceTimeout <= 0 {
		opts.ProduceTimeout = d.ProduceTimeout
	}
	if opts.ClientID == "" {
		opts.ClientID = d.ClientID
	}

	cfg := []kgo.Opt{
		kgo.SeedBrokers(opts.Brokers...),
		kgo.ClientID(opts.ClientID),
		kgo.MaxBufferedRecords(opts.MaxBufferedRecords),
		kgo.ProducerBatchMaxBytes(1 << 20),
		// Idempotent production, so a broker-side retry cannot duplicate a
		// record and give a device two positions where it reported one.
		kgo.ProducerLinger(5 * time.Millisecond),
	}
	if opts.RequireAllAcks {
		cfg = append(cfg, kgo.RequiredAcks(kgo.AllISRAcks()))
	} else {
		cfg = append(cfg, kgo.RequiredAcks(kgo.LeaderAck()), kgo.DisableIdempotentWrite())
	}
	if opts.Compression {
		cfg = append(cfg, kgo.ProducerBatchCompression(kgo.SnappyCompression()))
	}

	client, err := kgo.NewClient(cfg...)
	if err != nil {
		return nil, fmt.Errorf("kafka: connect: %w", err)
	}
	return &Sink{client: client, timeout: opts.ProduceTimeout}, nil
}

// NewSinkWithClient wraps an existing client, which is how tests point this at
// franz-go's in-process fake broker without a container.
func NewSinkWithClient(client *kgo.Client, timeout time.Duration) *Sink {
	if timeout <= 0 {
		timeout = DefaultOptions().ProduceTimeout
	}
	return &Sink{client: client, timeout: timeout}
}

// Ping verifies broker connectivity at startup.
func (s *Sink) Ping(ctx context.Context) error { return s.client.Ping(ctx) }

// Close flushes buffered records and shuts the producer down.
//
// This must complete before the process exits, or every deploy silently loses
// whatever was accepted but not yet sent. The flush runs under the caller's
// context so it shares the process shutdown budget rather than holding a
// terminating process open past it; a context with no deadline gets one.
func (s *Sink) Close(ctx context.Context) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	if err := s.client.Flush(ctx); err != nil {
		s.client.Close()
		return fmt.Errorf("kafka: flush on close: %w", err)
	}
	s.client.Close()
	return nil
}

// Send implements the events.Sink interface.
//
// The key is always the canonical device identity. Per-device ordering is a
// correctness requirement — a position report must not overtake an ignition-off
// event — and the partition key is the only thing that guarantees it.
func (s *Sink) Send(ctx context.Context, topic, key string, ev gateway.DeviceEvent) error {
	if key == "" {
		return errors.New("kafka: refusing to publish without a partition key")
	}

	payload, err := encode(ev)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	rec := &kgo.Record{
		Topic: topic,
		Key:   []byte(key),
		Value: payload,
		Headers: []kgo.RecordHeader{
			{Key: "kind", Value: []byte(ev.Kind)},
			{Key: "gateway", Value: []byte(ev.GatewayID)},
		},
		Timestamp: ev.IngestedAt,
	}
	return s.client.ProduceSync(ctx, rec).FirstErr()
}

// Envelope is the on-the-wire shape of an event.
//
// Both timestamps travel, always. Device time is data and server time is truth;
// a consumer that cannot tell them apart cannot order anything correctly.
type Envelope struct {
	Kind       string          `json:"kind"`
	Device     string          `json:"device"`
	GatewayID  string          `json:"gateway_id"`
	MsgID      uint16          `json:"msg_id"`
	OccurredAt time.Time       `json:"occurred_at,omitzero"`
	IngestedAt time.Time       `json:"ingested_at"`
	Serial     uint16          `json:"serial"`
	Body       json.RawMessage `json:"body,omitempty"`
}

func encode(ev gateway.DeviceEvent) ([]byte, error) {
	env := Envelope{
		Kind:       ev.Kind,
		Device:     string(ev.Device),
		GatewayID:  ev.GatewayID,
		MsgID:      uint16(ev.Msg.Header.MsgID),
		OccurredAt: ev.OccurredAt,
		IngestedAt: ev.IngestedAt,
		Serial:     ev.Msg.Header.Serial,
	}
	if ev.Msg.Body != nil {
		body, err := json.Marshal(ev.Msg.Body)
		if err != nil {
			return nil, fmt.Errorf("kafka: encode %s body: %w", ev.Msg.Header.MsgID, err)
		}
		env.Body = body
	}
	return json.Marshal(env)
}

// Decode parses an envelope from a consumed record.
func Decode(value []byte) (Envelope, error) {
	var env Envelope
	if err := json.Unmarshal(value, &env); err != nil {
		return Envelope{}, fmt.Errorf("kafka: decode envelope: %w", err)
	}
	return env, nil
}
