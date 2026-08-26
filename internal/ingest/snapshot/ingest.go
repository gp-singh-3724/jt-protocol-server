package snapshot

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Capture is one image a terminal uploaded.
type Capture struct {
	Device  jtid.CanonicalID
	MediaID uint32
	Channel uint8
	Format  uint8
	Event   uint8
	// At is the server receive time, which is authoritative.
	At time.Time
	// OccurredAt is the terminal's own clock reading, which is data.
	OccurredAt time.Time
	Latitude   float64
	Longitude  float64
	Data       []byte
}

// Extension returns the file extension implied by the format byte.
func (c Capture) Extension() string {
	switch c.Format {
	case 0:
		return ".jpg"
	case 1:
		return ".tif"
	case 2:
		return ".mp3"
	case 3:
		return ".wav"
	case 4:
		return ".wmv"
	default:
		return ".bin"
	}
}

// Ingest stores admitted captures and refuses the rest.
type Ingest struct {
	store blob.Store
	admit *Controller
	log   *slog.Logger
	now   func() time.Time

	stored  atomic.Uint64
	refused atomic.Uint64
	bytes   atomic.Uint64
}

// NewIngest constructs an Ingest.
func NewIngest(store blob.Store, admit *Controller, log *slog.Logger, now func() time.Time) *Ingest {
	if log == nil {
		log = slog.Default()
	}
	if now == nil {
		now = time.Now
	}
	return &Ingest{store: store, admit: admit, log: log, now: now}
}

// Stats returns what this ingest has done.
func (i *Ingest) Stats() (stored, refused, bytes uint64) {
	return i.stored.Load(), i.refused.Load(), i.bytes.Load()
}

// FromUpload builds a Capture from a decoded 0x0801 message.
func FromUpload(device jtid.CanonicalID, up *jt808.MultimediaUpload, at time.Time) Capture {
	return Capture{
		Device:     device,
		MediaID:    up.MediaID,
		Channel:    up.Channel,
		Format:     up.Format,
		Event:      up.Event,
		At:         at,
		OccurredAt: up.Location.Time,
		Latitude:   up.Location.Latitude(),
		Longitude:  up.Location.Longitude(),
		Data:       up.Payload,
	}
}

// Store admits and, if allowed, persists a capture.
//
// A refusal is a normal outcome rather than an error condition: the whole point
// of admission control is that refusing is routine and cheap.
func (i *Ingest) Store(ctx context.Context, c Capture) (blob.Object, Decision, error) {
	decision := i.admit.Admit(c.Device, len(c.Data), c.At)
	if !decision.Admitted {
		i.refused.Add(1)
		// Debug rather than warn: at fleet scale a refusal is the system
		// working, and logging each one at warning level would drown the log
		// in exactly the situation where it is needed.
		i.log.Debug("snapshot refused",
			"tenant", decision.Tenant, "reason", decision.Reason,
			"used", decision.UsedThisHour, "allowance", decision.Allowance)
		return blob.Object{}, decision, nil
	}

	name := fmt.Sprintf("%d-ch%d-%s%s",
		c.At.UTC().Unix(), c.Channel, strconv.FormatUint(uint64(c.MediaID), 10), c.Extension())
	key := blob.Key(blob.KindSnapshot, c.Device, c.At, name)

	// Coordinates are deliberately absent from the metadata. Location tied to a
	// device identity is personal data under India's DPDP Act, and object
	// metadata is neither access-controlled nor audited the way the telemetry
	// store is. The position lives on the location event instead, correlated by
	// media id.
	meta := map[string]string{
		"device":   string(c.Device),
		"channel":  strconv.Itoa(int(c.Channel)),
		"media_id": strconv.FormatUint(uint64(c.MediaID), 10),
		"event":    strconv.Itoa(int(c.Event)),
		"tenant":   decision.Tenant,
	}

	obj, err := i.store.Put(ctx, key, bytes.NewReader(c.Data), meta)
	if err != nil {
		return blob.Object{}, decision, fmt.Errorf("store snapshot: %w", err)
	}

	i.stored.Add(1)
	i.bytes.Add(uint64(len(c.Data)))
	return obj, decision, nil
}

// FromEvent builds a Capture from a decoded gateway event.
//
// This is the seam between the event backbone and object storage: the gateway
// publishes what it decoded, and a consumer decides whether to keep it. The
// gateway deliberately does not write to storage itself — it would couple the
// ingest path to a bucket's availability, and a slow write would then be able
// to stall a connection.
func FromEvent(ev gateway.DeviceEvent) (Capture, bool) {
	up, ok := ev.Msg.Body.(*jt808.MultimediaUpload)
	if !ok {
		return Capture{}, false
	}
	if len(up.Payload) == 0 {
		// A 0x0800 notice carries no payload; only the 0x0801 upload does.
		return Capture{}, false
	}
	return FromUpload(ev.Device, up, ev.IngestedAt), true
}
