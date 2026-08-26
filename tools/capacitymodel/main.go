// Command capacitymodel derives the capacity and cost figures for
// jt-protocol-server from docs/03-capacity/assumptions.yaml and regenerates the
// documents beside it. Every figure prints its own derivation so a reader can
// check the arithmetic without rerunning anything.
//
// Run via `make capacity`. CI regenerates and diffs, so stale documents fail
// the build rather than quietly misinforming.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	secondsPerDay   = 86400.0
	daysPerMonth    = 30.0
	secondsPerMonth = secondsPerDay * daysPerMonth
	daysPerYear     = 365.0
	bytesPerGB      = 1e9
	bytesPerTB      = 1e12
)

func main() {
	in := flag.String("in", "docs/03-capacity/assumptions.yaml", "assumptions file")
	out := flag.String("out", "docs/03-capacity", "output directory")
	flag.Parse()

	cfg, err := load(*in)
	if err != nil {
		fmt.Fprintln(os.Stderr, "capacitymodel:", err)
		os.Exit(1)
	}

	report := make([]ScenarioReport, 0, len(cfg.Scenarios))
	for _, s := range cfg.Scenarios {
		report = append(report, cfg.derive(s))
	}

	if err := writeAll(*out, cfg, report); err != nil {
		fmt.Fprintln(os.Stderr, "capacitymodel:", err)
		os.Exit(1)
	}
	fmt.Printf("capacitymodel: wrote %d scenarios to %s\n", len(report), *out)
}

// Assumption is one input value with the provenance needed to judge it later.
type Assumption struct {
	Value      float64 `yaml:"value"`
	Unit       string  `yaml:"unit"`
	Source     string  `yaml:"source"`
	Confidence string  `yaml:"confidence"`
}

// Scenario varies only the two inputs that dominate everything downstream.
type Scenario struct {
	Name             string  `yaml:"name"`
	Devices          float64 `yaml:"devices"`
	VideoConcurrency float64 `yaml:"video_concurrency"`
}

// Config mirrors assumptions.yaml.
type Config struct {
	Meta struct {
		Region    string `yaml:"region"`
		PriceDate string `yaml:"price_date"`
		Currency  string `yaml:"currency"`
	} `yaml:"meta"`
	Scenarios []Scenario `yaml:"scenarios"`

	Fleet struct {
		PositionInterval    Assumption `yaml:"position_interval"`
		HeartbeatInterval   Assumption `yaml:"heartbeat_interval"`
		NonPositionOverhead Assumption `yaml:"non_position_overhead"`
	} `yaml:"fleet"`

	Gateway struct {
		ConnsPerShard Assumption `yaml:"conns_per_shard"`
		BytesPerConn  Assumption `yaml:"bytes_per_conn"`
	} `yaml:"gateway"`

	Events struct {
		BytesPerLocationEvent Assumption `yaml:"bytes_per_location_event"`
		KafkaReplication      Assumption `yaml:"kafka_replication"`
		KafkaRetention        Assumption `yaml:"kafka_retention"`
	} `yaml:"events"`

	TelemetryStore struct {
		CompressedBytesPerRow Assumption `yaml:"compressed_bytes_per_row"`
		MergeHeadroom         Assumption `yaml:"merge_headroom"`
	} `yaml:"telemetry_store"`

	Media struct {
		MainBitrate     Assumption `yaml:"main_bitrate"`
		SubBitrate      Assumption `yaml:"sub_bitrate"`
		StreamsPerRelay Assumption `yaml:"streams_per_relay"`
	} `yaml:"media"`

	Snapshots struct {
		EnabledFraction Assumption `yaml:"enabled_fraction"`
		Interval        Assumption `yaml:"interval"`
		BytesPerImage   Assumption `yaml:"bytes_per_image"`
		Retention       Assumption `yaml:"retention"`
	} `yaml:"snapshots"`

	Prices struct {
		AWSEgressPerGB       Assumption `yaml:"aws_egress_per_gb"`
		AWSEgressTieredPerGB Assumption `yaml:"aws_egress_tiered_per_gb"`
		BaremetalEgressPerGB Assumption `yaml:"baremetal_egress_per_gb"`
		S3StandardPerGBMonth Assumption `yaml:"s3_standard_per_gb_month"`
	} `yaml:"prices"`
}

// ScenarioReport holds every derived figure for one scenario.
type ScenarioReport struct {
	Scenario Scenario `json:"scenario"`
	Signaling
	Storage
	MediaPlane
	Snapshots
	Costs
}

type Signaling struct {
	MessageRate  Result `json:"message_rate"`
	LocationRate Result `json:"location_rate"`
	RowsPerDay   Result `json:"rows_per_day"`
	RowsPerYear  Result `json:"rows_per_year"`
	Shards       Result `json:"shards"`
	GatewayRAM   Result `json:"gateway_ram"`
}

type Storage struct {
	ClickHouseTBPerYear Result `json:"clickhouse_tb_per_year"`
	ClickHouseProvision Result `json:"clickhouse_provision"`
	KafkaGBPerDay       Result `json:"kafka_gb_per_day"`
}

type MediaPlane struct {
	Streams     Result `json:"streams"`
	MainGbps    Result `json:"main_gbps"`
	SubGbps     Result `json:"sub_gbps"`
	MainTBMonth Result `json:"main_tb_month"`
	SubTBMonth  Result `json:"sub_tb_month"`
	RelayNodes  Result `json:"relay_nodes"`
}

type Snapshots struct {
	ImagesPerSec Result `json:"images_per_sec"`
	TBPerDay     Result `json:"tb_per_day"`
	ResidentTB   Result `json:"resident_tb"`
}

type Costs struct {
	MainOnAWS       Result `json:"main_on_aws"`
	SubOnAWS        Result `json:"sub_on_aws"`
	SubOnBaremetal  Result `json:"sub_on_baremetal"`
	SnapshotStorage Result `json:"snapshot_storage"`
}

func load(path string) (*Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // G304: path is a build-time flag, not user input
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if len(cfg.Scenarios) == 0 {
		return nil, fmt.Errorf("parse %s: no scenarios defined", path)
	}
	return &cfg, nil
}

func (c *Config) derive(s Scenario) ScenarioReport {
	devices := T("devices", s.Devices, "")

	// --- signaling ---
	posRate := Quotient("Position report rate", "msg/s",
		devices, T("position_interval", c.Fleet.PositionInterval.Value, "s"))

	msgRate := Product("Inbound message rate", "msg/s",
		posRate.Term(),
		T("non_position_overhead", c.Fleet.NonPositionOverhead.Value, ""))

	rowsDay := Product("Location rows per day", "rows/day",
		posRate.Term(), T("seconds_per_day", secondsPerDay, ""))

	rowsYear := Product("Location rows per year", "rows/yr",
		rowsDay.Term(), T("days_per_year", daysPerYear, ""))

	shards := Quotient("Gateway shards", "shards",
		devices, T("conns_per_shard", c.Gateway.ConnsPerShard.Value, ""))

	ram := Product("Gateway connection memory", "GB",
		devices,
		T("bytes_per_conn", c.Gateway.BytesPerConn.Value, "B"),
		T("1/bytes_per_GB", 1/bytesPerGB, ""))

	// --- storage ---
	chYear := Product("ClickHouse growth per year", "TB/yr",
		rowsYear.Term(),
		T("compressed_bytes_per_row", c.TelemetryStore.CompressedBytesPerRow.Value, "B"),
		T("1/bytes_per_TB", 1/bytesPerTB, ""))

	chProvision := Product("ClickHouse provisioned capacity", "TB",
		chYear.Term(),
		T("merge_headroom", c.TelemetryStore.MergeHeadroom.Value, ""))

	kafkaDay := Product("Kafka ingest per day", "GB/day",
		rowsDay.Term(),
		T("bytes_per_location_event", c.Events.BytesPerLocationEvent.Value, "B"),
		T("kafka_replication", c.Events.KafkaReplication.Value, ""),
		T("1/bytes_per_GB", 1/bytesPerGB, ""))

	// --- media ---
	streams := Product("Concurrent live streams", "streams",
		devices, T("video_concurrency", s.VideoConcurrency, ""))

	mainGbps := Product("Main-stream egress", "Gbps",
		streams.Term(),
		T("main_bitrate", c.Media.MainBitrate.Value, "Mbps"),
		T("1/1000", 0.001, ""))

	subGbps := Product("Sub-stream egress", "Gbps",
		streams.Term(),
		T("sub_bitrate", c.Media.SubBitrate.Value, "Mbps"),
		T("1/1000", 0.001, ""))

	mainTB := gbpsToTBMonth("Main-stream egress per month", mainGbps)
	subTB := gbpsToTBMonth("Sub-stream egress per month", subGbps)

	relays := Quotient("Relay nodes", "nodes",
		streams.Term(), T("streams_per_relay", c.Media.StreamsPerRelay.Value, ""))

	// --- snapshots ---
	imgSec := Product("Snapshot upload rate", "img/s",
		devices,
		T("enabled_fraction", c.Snapshots.EnabledFraction.Value, ""),
		T("1/interval", 1/c.Snapshots.Interval.Value, "1/s"))

	imgTBDay := Product("Snapshot ingest per day", "TB/day",
		imgSec.Term(),
		T("bytes_per_image", c.Snapshots.BytesPerImage.Value, "B"),
		T("seconds_per_day", secondsPerDay, ""),
		T("1/bytes_per_TB", 1/bytesPerTB, ""))

	residentTB := Product("Snapshot storage resident", "TB",
		imgTBDay.Term(), T("retention", c.Snapshots.Retention.Value, "days"))

	// --- costs ---
	return ScenarioReport{
		Scenario: s,
		Signaling: Signaling{
			MessageRate: msgRate, LocationRate: posRate,
			RowsPerDay: rowsDay, RowsPerYear: rowsYear,
			Shards: shards, GatewayRAM: ram,
		},
		Storage: Storage{
			ClickHouseTBPerYear: chYear, ClickHouseProvision: chProvision,
			KafkaGBPerDay: kafkaDay,
		},
		MediaPlane: MediaPlane{
			Streams: streams, MainGbps: mainGbps, SubGbps: subGbps,
			MainTBMonth: mainTB, SubTBMonth: subTB, RelayNodes: relays,
		},
		Snapshots: Snapshots{
			ImagesPerSec: imgSec, TBPerDay: imgTBDay, ResidentTB: residentTB,
		},
		Costs: Costs{
			MainOnAWS:      egressCost("Main stream on AWS", mainTB, c.Prices.AWSEgressTieredPerGB),
			SubOnAWS:       egressCost("Sub stream on AWS", subTB, c.Prices.AWSEgressTieredPerGB),
			SubOnBaremetal: egressCost("Sub stream on bare metal", subTB, c.Prices.BaremetalEgressPerGB),
			SnapshotStorage: Product("Snapshot storage cost", "USD/mo",
				residentTB.Term(),
				T("GB_per_TB", 1000, ""),
				T("s3_standard_per_gb_month", c.Prices.S3StandardPerGBMonth.Value, "USD")),
		},
	}
}

func gbpsToTBMonth(name string, gbps Result) Result {
	return Product(name, "TB/mo",
		gbps.Term(),
		T("1/8 (bits→bytes)", 0.125, ""),
		T("seconds_per_month", secondsPerMonth, ""),
		T("1/1000 (GB→TB)", 0.001, ""))
}

func egressCost(name string, tbMonth Result, price Assumption) Result {
	return Product(name, "USD/mo",
		tbMonth.Term(),
		T("GB_per_TB", 1000, ""),
		T("price_per_GB", price.Value, "USD"))
}

func writeAll(dir string, cfg *Config, reports []ScenarioReport) error {
	if err := writeGenerated(dir, "GENERATED-capacity.md", []byte(renderCapacity(cfg, reports))); err != nil {
		return err
	}
	if err := writeGenerated(dir, "GENERATED-cost.md", []byte(renderCost(cfg, reports))); err != nil {
		return err
	}
	j, err := json.MarshalIndent(map[string]any{
		"meta":      cfg.Meta,
		"scenarios": reports,
	}, "", "  ")
	if err != nil {
		return err
	}
	return writeGenerated(dir, "capacity.json", j)
}

// writeGenerated writes a checked-in generated artefact. These are documents
// and a JSON feed for the console, not secrets, so they take the repository's
// ordinary file mode.
func writeGenerated(dir, name string, content []byte) error {
	//nolint:gosec // G306: generated documentation, intentionally world-readable
	return os.WriteFile(filepath.Join(dir, name), content, 0o644)
}

func header(b *strings.Builder, cfg *Config, title, blurb string) {
	fmt.Fprintf(b, "# %s\n\n", title)
	fmt.Fprintf(b, "> Generated by `make capacity` from `assumptions.yaml`. Do not edit by hand —\n")
	fmt.Fprintf(b, "> CI regenerates this file and fails if it differs.\n\n")
	fmt.Fprintf(b, "%s\n\n", blurb)
	fmt.Fprintf(b, "Region `%s` · prices as of `%s` · currency %s\n\n",
		cfg.Meta.Region, cfg.Meta.PriceDate, cfg.Meta.Currency)
}

func renderCapacity(cfg *Config, reports []ScenarioReport) string {
	var b strings.Builder
	header(&b, cfg, "Capacity model",
		"Every figure below shows the formula it came from and the values that were substituted into it.")

	b.WriteString("## Summary\n\n")
	b.WriteString("| Scenario | Devices | Msg/s | Rows/day | Shards | Streams | Sub-stream egress |\n")
	b.WriteString("|---|---|---|---|---|---|---|\n")
	for _, r := range reports {
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s Gbps |\n",
			r.Scenario.Name, num(r.Scenario.Devices), num(r.MessageRate.Value),
			num(r.RowsPerDay.Value), num(ceil(r.Shards.Value)),
			num(r.Streams.Value), num(r.SubGbps.Value))
	}
	b.WriteString("\n")

	for _, r := range reports {
		fmt.Fprintf(&b, "## Scenario: %s\n\n", r.Scenario.Name)
		fmt.Fprintf(&b, "%s devices, %s%% of the fleet streaming live at peak.\n\n",
			num(r.Scenario.Devices), num(r.Scenario.VideoConcurrency*100))

		section(&b, "Signaling plane", r.LocationRate, r.MessageRate,
			r.RowsPerDay, r.RowsPerYear, r.Shards, r.GatewayRAM)
		section(&b, "Storage", r.ClickHouseTBPerYear, r.ClickHouseProvision, r.KafkaGBPerDay)
		section(&b, "Media plane", r.Streams, r.MainGbps, r.SubGbps,
			r.MainTBMonth, r.SubTBMonth, r.RelayNodes)
		section(&b, "Snapshots", r.ImagesPerSec, r.TBPerDay, r.ResidentTB)
	}

	b.WriteString(renderAssumptions(cfg))
	return b.String()
}

func renderCost(cfg *Config, reports []ScenarioReport) string {
	var b strings.Builder
	header(&b, cfg, "Cost model",
		"Live-video egress dominates every other cost in this system. That is the reason the media relay is built to be relocatable — see `egress-economics.md`.")

	b.WriteString("## Egress: the decision that shapes the architecture\n\n")
	b.WriteString("| Scenario | Main on AWS | Sub on AWS | Sub on bare metal | Saving |\n")
	b.WriteString("|---|---|---|---|---|\n")
	for _, r := range reports {
		saving := r.SubOnAWS.Value - r.SubOnBaremetal.Value
		fmt.Fprintf(&b, "| %s | $%s/mo | $%s/mo | $%s/mo | **$%s/yr** |\n",
			r.Scenario.Name, num(r.MainOnAWS.Value), num(r.SubOnAWS.Value),
			num(r.SubOnBaremetal.Value), num(saving*12))
	}
	b.WriteString("\nThe main-stream column is why sub-stream is the live-view default, ")
	b.WriteString("and the last column is why the relay must stay relocatable.\n\n")

	for _, r := range reports {
		fmt.Fprintf(&b, "## Scenario: %s\n\n", r.Scenario.Name)
		section(&b, "Egress", r.MainOnAWS, r.SubOnAWS, r.SubOnBaremetal)
		section(&b, "Object storage", r.SnapshotStorage)
	}
	return b.String()
}

func section(b *strings.Builder, title string, results ...Result) {
	fmt.Fprintf(b, "### %s\n\n```\n", title)
	for _, r := range results {
		r.Render(b)
	}
	b.WriteString("```\n\n")
}

func renderAssumptions(cfg *Config) string {
	var b strings.Builder
	b.WriteString("## Inputs\n\n")
	b.WriteString("Low-confidence inputs are the ones to attack first when reality diverges.\n\n")
	b.WriteString("| Input | Value | Confidence | Source |\n|---|---|---|---|\n")

	rows := collect(cfg)
	sort.SliceStable(rows, func(i, j int) bool {
		return confidenceRank(rows[i].a.Confidence) < confidenceRank(rows[j].a.Confidence)
	})
	for _, r := range rows {
		fmt.Fprintf(&b, "| `%s` | %s %s | %s | %s |\n",
			r.name, num(r.a.Value), r.a.Unit, r.a.Confidence, r.a.Source)
	}
	return b.String()
}

type namedAssumption struct {
	name string
	a    Assumption
}

func collect(c *Config) []namedAssumption {
	return []namedAssumption{
		{"fleet.position_interval", c.Fleet.PositionInterval},
		{"fleet.heartbeat_interval", c.Fleet.HeartbeatInterval},
		{"fleet.non_position_overhead", c.Fleet.NonPositionOverhead},
		{"gateway.conns_per_shard", c.Gateway.ConnsPerShard},
		{"gateway.bytes_per_conn", c.Gateway.BytesPerConn},
		{"events.bytes_per_location_event", c.Events.BytesPerLocationEvent},
		{"events.kafka_replication", c.Events.KafkaReplication},
		{"telemetry_store.compressed_bytes_per_row", c.TelemetryStore.CompressedBytesPerRow},
		{"telemetry_store.merge_headroom", c.TelemetryStore.MergeHeadroom},
		{"media.main_bitrate", c.Media.MainBitrate},
		{"media.sub_bitrate", c.Media.SubBitrate},
		{"media.streams_per_relay", c.Media.StreamsPerRelay},
		{"snapshots.enabled_fraction", c.Snapshots.EnabledFraction},
		{"snapshots.interval", c.Snapshots.Interval},
		{"snapshots.bytes_per_image", c.Snapshots.BytesPerImage},
		{"prices.aws_egress_per_gb", c.Prices.AWSEgressPerGB},
		{"prices.aws_egress_tiered_per_gb", c.Prices.AWSEgressTieredPerGB},
		{"prices.baremetal_egress_per_gb", c.Prices.BaremetalEgressPerGB},
		{"prices.s3_standard_per_gb_month", c.Prices.S3StandardPerGBMonth},
	}
}

func confidenceRank(c string) int {
	switch c {
	case "low":
		return 0
	case "medium":
		return 1
	default:
		return 2
	}
}

func ceil(v float64) float64 {
	if v == float64(int64(v)) {
		return v
	}
	return float64(int64(v) + 1)
}
