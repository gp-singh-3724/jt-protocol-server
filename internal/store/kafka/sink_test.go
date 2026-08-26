package kafka_test

import (
	"context"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kfake"
	"github.com/twmb/franz-go/pkg/kgo"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	kafkastore "github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

const (
	device = jtid.CanonicalID("861234567890123")
	topic  = "jt.telemetry.location.v1"
)

// newBroker starts an in-process Kafka. This speaks the real protocol with the
// real client, so the tests exercise partitioning and headers rather than a
// mock's idea of them — and it starts in milliseconds without a container.
func newBroker(t *testing.T) (*kfake.Cluster, *kgo.Client) {
	t.Helper()
	cluster, err := kfake.NewCluster(kfake.NumBrokers(1), kfake.SeedTopics(4, topic))
	if err != nil {
		t.Fatalf("kfake.NewCluster() error = %v", err)
	}
	t.Cleanup(cluster.Close)

	client, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.AllowAutoTopicCreation(),
	)
	if err != nil {
		t.Fatalf("kgo.NewClient() error = %v", err)
	}
	t.Cleanup(client.Close)
	return cluster, client
}

func locationEvent(dev jtid.CanonicalID, at time.Time) gateway.DeviceEvent {
	return gateway.DeviceEvent{
		Kind: "location", Device: dev, GatewayID: "gw-test",
		OccurredAt: at.Add(-2 * time.Second), IngestedAt: at,
		Msg: jt808.Message{
			Header: jt808.Header{MsgID: jt808.MsgLocationReport, Serial: 7},
			Body: &jt808.LocationReport{
				Status: jt808.StatusPositioned, LatRaw: 28613900, LonRaw: 77209000,
				SpeedDeci: 425, Heading: 271, Time: at.Add(-2 * time.Second),
			},
		},
	}
}

func TestSendAndDecode(t *testing.T) {
	cluster, client := newBroker(t)
	sink := kafkastore.NewSinkWithClient(client, 5*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	at := time.Now().UTC().Truncate(time.Millisecond)
	if err := sink.Send(ctx, topic, string(device), locationEvent(device, at)); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	consumer, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		t.Fatalf("consumer error = %v", err)
	}
	defer consumer.Close()

	fetches := consumer.PollRecords(ctx, 1)
	if errs := fetches.Errors(); len(errs) > 0 {
		t.Fatalf("poll errors: %v", errs)
	}
	records := fetches.Records()
	if len(records) != 1 {
		t.Fatalf("fetched %d records, want 1", len(records))
	}

	rec := records[0]
	if string(rec.Key) != string(device) {
		t.Errorf("partition key = %q, want the canonical device identity %q", rec.Key, device)
	}

	env, err := kafkastore.Decode(rec.Value)
	if err != nil {
		t.Fatalf("Decode() error = %v", err)
	}
	if env.Device != string(device) || env.Kind != "location" {
		t.Errorf("envelope = %+v", env)
	}
	// Both clocks must travel. Device time is data, server time is truth; a
	// consumer that cannot tell them apart cannot order anything correctly.
	if env.IngestedAt.IsZero() || env.OccurredAt.IsZero() {
		t.Errorf("envelope lost a timestamp: ingested=%v occurred=%v", env.IngestedAt, env.OccurredAt)
	}
	if !env.OccurredAt.Before(env.IngestedAt) {
		t.Error("device time and server time were conflated")
	}
	if env.MsgID != uint16(jt808.MsgLocationReport) {
		t.Errorf("MsgID = %#x, want %#x", env.MsgID, uint16(jt808.MsgLocationReport))
	}
	if len(env.Body) == 0 {
		t.Error("envelope carries no body")
	}
}

// TestPerDeviceOrderingIsPreserved is the property the partition key exists
// for. Per-device ordering is a correctness requirement — a position must not
// overtake an ignition-off event — and it holds only because every record for
// one device lands on one partition.
func TestPerDeviceOrderingIsPreserved(t *testing.T) {
	cluster, client := newBroker(t)
	sink := kafkastore.NewSinkWithClient(client, 5*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const n = 30
	base := time.Now().UTC()
	for i := range n {
		ev := locationEvent(device, base.Add(time.Duration(i)*time.Second))
		ev.Msg.Header.Serial = uint16(i)
		if err := sink.Send(ctx, topic, string(device), ev); err != nil {
			t.Fatalf("Send(%d) error = %v", i, err)
		}
	}

	consumer, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		t.Fatalf("consumer error = %v", err)
	}
	defer consumer.Close()

	var serials []uint16
	partitions := map[int32]bool{}
	for len(serials) < n {
		fetches := consumer.PollRecords(ctx, n)
		if errs := fetches.Errors(); len(errs) > 0 {
			t.Fatalf("poll errors: %v", errs)
		}
		for _, rec := range fetches.Records() {
			env, err := kafkastore.Decode(rec.Value)
			if err != nil {
				t.Fatalf("Decode() error = %v", err)
			}
			serials = append(serials, env.Serial)
			partitions[rec.Partition] = true
		}
	}

	if len(partitions) != 1 {
		t.Errorf("one device's records spread across %d partitions; ordering is not guaranteed", len(partitions))
	}
	for i, s := range serials {
		if s != uint16(i) {
			t.Fatalf("record %d carries serial %d — ordering was not preserved", i, s)
		}
	}
}

// TestRefusesEventWithoutPartitionKey pins invariant 4. Publishing without a
// key would scatter one device's events across partitions and silently break
// ordering, which is far worse than a refusal.
func TestRefusesEventWithoutPartitionKey(t *testing.T) {
	_, client := newBroker(t)
	sink := kafkastore.NewSinkWithClient(client, 5*time.Second)

	err := sink.Send(context.Background(), topic, "", locationEvent(device, time.Now()))
	if err == nil {
		t.Error("Send() accepted an event with no partition key")
	}
}

func TestHeadersCarryRoutingHints(t *testing.T) {
	cluster, client := newBroker(t)
	sink := kafkastore.NewSinkWithClient(client, 5*time.Second)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := sink.Send(ctx, topic, string(device), locationEvent(device, time.Now())); err != nil {
		t.Fatalf("Send() error = %v", err)
	}

	consumer, err := kgo.NewClient(
		kgo.SeedBrokers(cluster.ListenAddrs()...),
		kgo.ConsumeTopics(topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		t.Fatalf("consumer error = %v", err)
	}
	defer consumer.Close()

	records := consumer.PollRecords(ctx, 1).Records()
	if len(records) == 0 {
		t.Fatal("no records fetched")
	}

	// Headers let a consumer filter without decoding the whole body, which
	// matters at 13,300 events a second.
	found := map[string]string{}
	for _, h := range records[0].Headers {
		found[h.Key] = string(h.Value)
	}
	if found["kind"] != "location" {
		t.Errorf("kind header = %q, want location", found["kind"])
	}
	if found["gateway"] != "gw-test" {
		t.Errorf("gateway header = %q, want gw-test", found["gateway"])
	}
}
