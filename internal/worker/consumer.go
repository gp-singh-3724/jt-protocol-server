package worker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
)

// ConsumerConfig parameterises a Consumer.
type ConsumerConfig struct {
	// Brokers is the seed broker list.
	Brokers []string
	// Group is the consumer group. Instances sharing it split the partitions.
	Group string
	// Topics is what to consume.
	Topics []string
	// PollTimeout bounds one fetch, which also bounds how long shutdown waits.
	PollTimeout time.Duration
	// FlushInterval drives a flush even when nothing is arriving, so a quiet
	// fleet's last partial batch does not sit unwritten.
	FlushInterval time.Duration
}

// DefaultConsumerConfig returns a configuration consuming every topic the
// gateway produces.
func DefaultConsumerConfig(brokers ...string) ConsumerConfig {
	if len(brokers) == 0 {
		brokers = []string{"127.0.0.1:9092"}
	}
	return ConsumerConfig{
		Brokers: brokers,
		Group:   "jt-worker",
		Topics: []string{
			"jt.telemetry.location.v1",
			"jt.alarm.event.v1",
			"jt.device.lifecycle.v1",
			"jt.media.upload.v1",
		},
		PollTimeout:   2 * time.Second,
		FlushInterval: time.Second,
	}
}

// Consumer feeds a Worker from Kafka.
//
// Offsets are committed only after the batch they belong to has been written.
// Committing on receipt would be simpler and would silently lose a batch on
// every crash — at 13,300 events a second, that is tens of thousands of
// positions per restart.
type Consumer struct {
	cfg    ConsumerConfig
	client *kgo.Client
	worker *Worker
	log    *slog.Logger

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// NewConsumer connects a Consumer.
func NewConsumer(cfg ConsumerConfig, w *Worker, log *slog.Logger) (*Consumer, error) {
	if w == nil {
		return nil, errors.New("worker: a worker is required")
	}
	if len(cfg.Brokers) == 0 {
		return nil, errors.New("worker: at least one broker is required")
	}
	d := DefaultConsumerConfig()
	if cfg.Group == "" {
		cfg.Group = d.Group
	}
	if len(cfg.Topics) == 0 {
		cfg.Topics = d.Topics
	}
	if cfg.PollTimeout <= 0 {
		cfg.PollTimeout = d.PollTimeout
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = d.FlushInterval
	}
	if log == nil {
		log = slog.Default()
	}

	client, err := kgo.NewClient(
		kgo.SeedBrokers(cfg.Brokers...),
		kgo.ConsumerGroup(cfg.Group),
		kgo.ConsumeTopics(cfg.Topics...),
		// Manual commits, so an offset advances only after the rows behind it
		// are durably written.
		kgo.DisableAutoCommit(),
		kgo.FetchMaxWait(cfg.PollTimeout),
	)
	if err != nil {
		return nil, err
	}
	return &Consumer{
		cfg: cfg, client: client, worker: w, log: log,
		stop: make(chan struct{}), done: make(chan struct{}),
	}, nil
}

// NewConsumerWithClient wraps an existing client, which is how tests point this
// at an in-process broker.
func NewConsumerWithClient(cfg ConsumerConfig, client *kgo.Client, w *Worker, log *slog.Logger) *Consumer {
	if log == nil {
		log = slog.Default()
	}
	if cfg.PollTimeout <= 0 {
		cfg.PollTimeout = DefaultConsumerConfig().PollTimeout
	}
	if cfg.FlushInterval <= 0 {
		cfg.FlushInterval = DefaultConsumerConfig().FlushInterval
	}
	return &Consumer{
		cfg: cfg, client: client, worker: w, log: log,
		stop: make(chan struct{}), done: make(chan struct{}),
	}
}

// Run consumes until the context is cancelled or Close is called.
func (c *Consumer) Run(ctx context.Context) error {
	defer close(c.done)

	ticker := time.NewTicker(c.cfg.FlushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return c.drain(context.WithoutCancel(ctx))
		case <-c.stop:
			return c.drain(context.WithoutCancel(ctx))
		case <-ticker.C:
			if c.worker.Due() {
				c.worker.Flush(ctx)
				c.commit(ctx)
			}
			continue
		default:
		}

		pollCtx, cancel := context.WithTimeout(ctx, c.cfg.PollTimeout)
		fetches := c.client.PollFetches(pollCtx)
		cancel()

		if errs := fetches.Errors(); len(errs) > 0 {
			for _, e := range errs {
				if errors.Is(e.Err, context.DeadlineExceeded) || errors.Is(e.Err, context.Canceled) {
					continue
				}
				c.log.Warn("fetch failed", "topic", e.Topic, "partition", e.Partition, "err", e.Err)
			}
		}

		var n int
		fetches.EachRecord(func(rec *kgo.Record) {
			env, err := kafka.Decode(rec.Value)
			if err != nil {
				// A record that cannot even be parsed as an envelope is
				// counted and skipped: blocking the partition behind it would
				// stop every device on it.
				c.log.Warn("undecodable record", "topic", rec.Topic, "offset", rec.Offset, "err", err)
				return
			}
			c.worker.Handle(ctx, env)
			n++
		})

		if n == 0 {
			continue
		}
		// Flush before committing, so an offset never advances past rows that
		// are still only in memory.
		c.worker.Flush(ctx)
		c.commit(ctx)
	}
}

func (c *Consumer) commit(ctx context.Context) {
	if err := c.client.CommitUncommittedOffsets(ctx); err != nil {
		c.log.Warn("offset commit failed", "err", err)
	}
}

// drain writes whatever is queued and commits, so a shutdown does not lose the
// batch in flight.
func (c *Consumer) drain(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c.worker.Flush(ctx)
	c.commit(ctx)
	return nil
}

// Close stops consumption and waits for the final flush.
func (c *Consumer) Close() error {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
	c.client.Close()
	return nil
}
