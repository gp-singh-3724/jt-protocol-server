package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/kafka"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// errNoDevice means an event arrived without a partition key, which should be
// impossible: the publisher refuses to send one.
var errNoDevice = errors.New("snapshot: event carries no device")

// StoreEvent admits and stores a capture that arrived over the backbone.
//
// This is what closes the loop from the gateway to object storage without the
// gateway ever touching a bucket. A refusal is returned as a nil error with
// nothing stored: admission control refusing is the system working, not an
// error condition, and treating it as one would fill the log with noise
// precisely when the log is needed.
func (i *Ingest) StoreEvent(ctx context.Context, env kafka.Envelope) error {
	if env.Device == "" {
		return errNoDevice
	}
	if len(env.Body) == 0 {
		return nil
	}

	body, ok := jt808.NewBody(jt808.MsgID(env.MsgID))
	if !ok {
		return nil
	}
	if err := json.Unmarshal(env.Body, body); err != nil {
		return fmt.Errorf("snapshot: decode %s body: %w", jt808.MsgID(env.MsgID), err)
	}

	up, ok := body.(*jt808.MultimediaUpload)
	if !ok || len(up.Payload) == 0 {
		// A 0x0800 notice carries no payload; only the 0x0801 upload does.
		return nil
	}

	capture := FromUpload(jtid.CanonicalID(env.Device), up, env.IngestedAt)
	_, _, err := i.Store(ctx, capture)
	return err
}
