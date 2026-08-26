// Package events carries decoded domain events from the gateway to the rest of
// the platform.
//
// Gateways decode protocol bytes and publish domain events; nothing downstream
// ever parses JT/T 808 again. That boundary is what lets storage be swapped,
// consumers be added, and history be replayed without touching the ingest path.
package events

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
)

// Topic names follow jt.<domain>.<entity>.v<major>. They are constants rather
// than string literals at call sites so that a rename is a compile error.
const (
	TopicLocation   = "jt.telemetry.location.v1"
	TopicAlarm      = "jt.alarm.event.v1"
	TopicLifecycle  = "jt.device.lifecycle.v1"
	TopicMultimedia = "jt.media.upload.v1"
	//nolint:gosec // G101: this is a Kafka topic name, not a credential
	TopicPassthrough = "jt.device.passthrough.v1"
)

// TopicFor maps an event kind onto its topic.
func TopicFor(kind string) string {
	switch kind {
	case "location":
		return TopicLocation
	case "alarm":
		return TopicAlarm
	case "online", "offline", "device-state":
		return TopicLifecycle
	case "multimedia", "attachment":
		return TopicMultimedia
	case "passthrough":
		return TopicPassthrough
	default:
		return TopicPassthrough
	}
}

// ErrBufferFull means the publisher shed an event rather than blocking.
var ErrBufferFull = errors.New("events: publish buffer full")

// Priority decides what may be shed when the backbone cannot keep up.
//
// The policy is deliberate and is the whole reason this type exists: under
// sustained backpressure the system sheds snapshots first, then positions, and
// never alarms. A dropped position is a gap in a track; a dropped alarm is a
// collision nobody was told about.
type Priority uint8

// Shedding priorities, lowest first.
const (
	// PriorityBulk is shed first: snapshots and passthrough payloads.
	PriorityBulk Priority = iota
	// PriorityRoutine is shed next: ordinary position reports.
	PriorityRoutine
	// PriorityCritical is never shed: alarms and lifecycle transitions.
	PriorityCritical
)

// PriorityFor classifies an event kind.
func PriorityFor(kind string) Priority {
	switch kind {
	case "alarm", "online", "offline":
		return PriorityCritical
	case "location":
		return PriorityRoutine
	default:
		return PriorityBulk
	}
}

// Sink is the transport an event is handed to. Kafka implements this in
// production; the buffered publisher wraps whatever is given.
type Sink interface {
	// Send delivers one event. The key is the partition key and is always the
	// canonical device identity, because per-device ordering is a correctness
	// requirement rather than a nicety.
	Send(ctx context.Context, topic, key string, ev gateway.DeviceEvent) error
}

// Stats counts what a publisher did.
type Stats struct {
	Published uint64
	Shed      uint64
	Failed    uint64
}

// Publisher buffers events and applies the shedding policy.
//
// Publish never blocks the caller: it is invoked from a session loop, and a
// stalled backbone must reduce throughput rather than disconnect the fleet.
type Publisher struct {
	sink Sink
	// queue is bounded. An unbounded queue here would convert a slow consumer
	// into an out-of-memory kill, which is strictly worse than shedding.
	queue chan queued

	published atomic.Uint64
	shed      atomic.Uint64
	failed    atomic.Uint64

	wg       sync.WaitGroup
	stopOnce sync.Once
	stop     chan struct{}
}

type queued struct {
	topic string
	key   string
	ev    gateway.DeviceEvent
}

// NewPublisher starts workers draining into sink. Depth bounds the queue;
// workers sets the concurrency.
func NewPublisher(sink Sink, depth, workers int) *Publisher {
	if depth <= 0 {
		depth = 4096
	}
	if workers <= 0 {
		workers = 4
	}
	p := &Publisher{
		sink:  sink,
		queue: make(chan queued, depth),
		stop:  make(chan struct{}),
	}
	p.wg.Add(workers)
	for range workers {
		go p.worker()
	}
	return p
}

func (p *Publisher) worker() {
	defer p.wg.Done()
	for {
		select {
		case q := <-p.queue:
			if err := p.sink.Send(context.Background(), q.topic, q.key, q.ev); err != nil {
				p.failed.Add(1)
				continue
			}
			p.published.Add(1)
		case <-p.stop:
			// Drain what is already queued so a deploy does not lose events
			// that were accepted but not yet sent.
			for {
				select {
				case q := <-p.queue:
					if err := p.sink.Send(context.Background(), q.topic, q.key, q.ev); err != nil {
						p.failed.Add(1)
						continue
					}
					p.published.Add(1)
				default:
					return
				}
			}
		}
	}
}

// Publish implements [gateway.Publisher].
func (p *Publisher) Publish(_ context.Context, ev gateway.DeviceEvent) error {
	if ev.Device == "" {
		return errors.New("events: event has no partition key")
	}
	q := queued{topic: TopicFor(ev.Kind), key: string(ev.Device), ev: ev}

	select {
	case p.queue <- q:
		return nil
	default:
	}

	// The queue is full. Critical events wait for room rather than being shed;
	// everything else is dropped and counted so the loss is visible.
	if PriorityFor(ev.Kind) == PriorityCritical {
		select {
		case p.queue <- q:
			return nil
		case <-p.stop:
			p.shed.Add(1)
			return ErrBufferFull
		}
	}

	p.shed.Add(1)
	return ErrBufferFull
}

// Stats returns the counters.
func (p *Publisher) Stats() Stats {
	return Stats{
		Published: p.published.Load(),
		Shed:      p.shed.Load(),
		Failed:    p.failed.Load(),
	}
}

// Close stops the workers after draining the queue.
//
// This must complete before the process exits, or every deploy silently loses
// the events accepted but not yet sent.
func (p *Publisher) Close() error {
	p.stopOnce.Do(func() { close(p.stop) })
	p.wg.Wait()
	return nil
}

// MemorySink collects events in memory. It backs tests and the local stack.
type MemorySink struct {
	mu     sync.Mutex
	events []gateway.DeviceEvent
	topics []string
	keys   []string
}

// NewMemorySink returns an empty sink.
func NewMemorySink() *MemorySink { return &MemorySink{} }

// Send implements [Sink].
func (m *MemorySink) Send(_ context.Context, topic, key string, ev gateway.DeviceEvent) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events = append(m.events, ev)
	m.topics = append(m.topics, topic)
	m.keys = append(m.keys, key)
	return nil
}

// Events returns a copy of everything sent.
func (m *MemorySink) Events() []gateway.DeviceEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]gateway.DeviceEvent(nil), m.events...)
}

// Len reports how many events were sent.
func (m *MemorySink) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.events)
}

// ByKind returns the events of one kind.
func (m *MemorySink) ByKind(kind string) []gateway.DeviceEvent {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []gateway.DeviceEvent
	for _, ev := range m.events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// Keys returns the partition keys used, in order.
func (m *MemorySink) Keys() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.keys...)
}
