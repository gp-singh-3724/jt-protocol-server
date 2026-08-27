package attach

import (
	"bytes"
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtsatl"
)

// accept applies one file packet to the partial file it belongs to.
func (s *Server) accept(ctx context.Context, pkt *jtsatl.FilePacket) error {
	now := s.now()
	s.expire(now)

	manifest, file, ok := s.match(ctx, pkt.Name)
	if !ok {
		// A file for an alarm nobody announced. Refusing is what stops this
		// port being a way to write into object storage, and it is also the
		// only honest answer: there would be nothing to attach the file to.
		s.stats.orphaned.Add(1)
		return fmt.Errorf("%w: %q", ErrUnknownAlarm, pkt.Name)
	}

	key := partialKey{alarm: manifest.Identifier.String(), name: pkt.Name}

	s.mu.Lock()
	p, exists := s.partial[key]
	if !exists {
		if s.held+int64(file.Size) > s.cfg.MaxBytesGlobal {
			s.mu.Unlock()
			s.stats.filesRejected.Add(1)
			return fmt.Errorf("%w: global budget of %d bytes", ErrBudget, s.cfg.MaxBytesGlobal)
		}
		p = &partialFile{
			device:   manifest.Device,
			declared: file.Size,
			buf:      make([]byte, file.Size),
			deadline: now.Add(s.cfg.SessionTTL),
		}
		s.partial[key] = p
		s.held += int64(file.Size)
	}

	end := int(pkt.Offset) + len(pkt.Data)
	if int(pkt.Offset) > len(p.buf) || end > len(p.buf) {
		// A chunk claiming to land beyond the announced size. The manifest is
		// the platform's only statement of how large this file should be, so a
		// packet that disagrees is discarded rather than allowed to grow it.
		s.mu.Unlock()
		s.stats.filesRejected.Add(1)
		return fmt.Errorf("%w: chunk at %d..%d exceeds the announced %d bytes",
			ErrBudget, pkt.Offset, end, len(p.buf))
	}

	copy(p.buf[pkt.Offset:end], pkt.Data)
	p.deadline = now.Add(s.cfg.SessionTTL)

	// Completion is inferred from coverage rather than from a 0x1212, because
	// not every terminal sends one.
	complete := end >= len(p.buf) && p.covered(end)
	if !complete {
		s.mu.Unlock()
		return nil
	}

	data := p.buf
	device := p.device
	delete(s.partial, key)
	s.held -= int64(len(data))
	s.mu.Unlock()

	return s.persist(ctx, manifest, pkt.Name, device, data, now)
}

// covered reports whether the file appears fully received.
//
// Terminals send chunks sequentially, so reaching the declared end is the
// practical signal. Tracking every received range would be more rigorous but
// would also mean holding an interval set per file across the fleet, which is
// not worth it for a transfer that is sequential in practice.
func (p *partialFile) covered(end int) bool { return end >= int(p.declared) }

// match finds the manifest and file entry a packet name belongs to.
//
// Terminals name attachment files with an encoding of the alarm they belong to,
// but the exact scheme is vendor-specific. Matching on the manifest's declared
// names is the only reading that works without knowing it.
func (s *Server) match(ctx context.Context, name string) (*Manifest, jtsatl.FileInfo, bool) {
	base := path.Base(strings.ReplaceAll(name, "\\", "/"))

	if m, f, ok := s.matchLocal(base, name); ok {
		return m, f, true
	}
	return s.matchRemote(ctx, base)
}

// matchLocal finds the manifest that declared a filename, and refuses when
// more than one did.
//
// Ranging over a map and returning the first hit chose the winner at random
// per packet — precisely the guess the Redis index refuses to make. One
// vehicle's cabin video would be filed under another vehicle's alarm, and
// which one would differ between packets of the same file.
//
// Refusing here is not a lost upload: the terminal retries, and by then the
// colliding alarm has usually expired.
func (s *Server) matchLocal(base, name string) (*Manifest, jtsatl.FileInfo, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var found *Manifest
	var info jtsatl.FileInfo
	for _, m := range s.manifests {
		for _, f := range m.Files {
			if f.Name != base && f.Name != name {
				continue
			}
			if found != nil && found.Identifier.String() != m.Identifier.String() {
				s.stats.orphaned.Add(1)
				s.log.Warn("two live alarms declared one filename; refusing to guess",
					"first", found.Identifier.String(), "second", m.Identifier.String())
				return nil, jtsatl.FileInfo{}, false
			}
			found, info = m, f
		}
	}
	if found == nil {
		return nil, jtsatl.FileInfo{}, false
	}
	return found, info, true
}

// matchRemote asks the manifest source and, on a hit, adopts the manifest
// locally so the rest of the alarm's files resolve without another round trip.
func (s *Server) matchRemote(ctx context.Context, base string) (*Manifest, jtsatl.FileInfo, bool) {
	if s.source == nil {
		return nil, jtsatl.FileInfo{}, false
	}
	remote, err := s.source.LookupByFile(ctx, base)
	if err != nil {
		// Includes the ambiguous case, where more than one live alarm declared
		// this name. Refusing is the point: attributing the file to either
		// would be a guess, and the wrong guess attaches one vehicle's video to
		// another vehicle's alarm.
		s.log.Debug("no manifest for attachment", "err", err)
		return nil, jtsatl.FileInfo{}, false
	}

	id, err := jtsatl.ParseAlarmIdentifier(remote.Identifier)
	if err != nil {
		s.log.Warn("manifest carries an unparseable alarm identifier", "err", err)
		return nil, jtsatl.FileInfo{}, false
	}

	m := Manifest{
		Device: remote.Device, Identifier: id, AlarmNumber: remote.AlarmNumber,
		ExpiresAt: s.now().Add(s.cfg.SessionTTL),
	}
	for _, f := range remote.Files {
		m.Files = append(m.Files, jtsatl.FileInfo{Name: f.Name, Type: f.Type, Size: f.Size})
	}

	// Adopting a manifest whose filenames a live alarm here already claims
	// would recreate the collision locally, where the Redis index can no
	// longer see it — the next packet would match the adopted manifest without
	// ever consulting the guard.
	if s.claimsCollide(&m) {
		s.stats.orphaned.Add(1)
		s.log.Warn("a remote manifest claims a filename a live alarm already holds; refusing",
			"alarm", id.String())
		return nil, jtsatl.FileInfo{}, false
	}
	if err := s.Announce(m); err != nil {
		s.log.Warn("adopting a remote manifest was refused", "err", err)
		return nil, jtsatl.FileInfo{}, false
	}
	return s.matchLocal(base, base)
}

// claimsCollide reports whether any of a manifest's filenames is already
// declared by a different live alarm.
func (s *Server) claimsCollide(m *Manifest) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	id := m.Identifier.String()
	for _, f := range m.Files {
		for otherID, other := range s.manifests {
			if otherID == id {
				continue
			}
			for _, of := range other.Files {
				if of.Name == f.Name {
					return true
				}
			}
		}
	}
	return false
}

// persist stores a completed attachment and retires its manifest entry.
func (s *Server) persist(ctx context.Context, m *Manifest, name string, device jtid.CanonicalID, data []byte, now time.Time) error {
	key := blob.Key(blob.KindAttachment, device, now,
		path.Join(m.Identifier.String(), sanitise(name)))

	// The alarm identifier is in the key rather than only in metadata, so an
	// investigator can list every file for one event with a prefix scan.
	_, err := s.store.Put(ctx, key, bytes.NewReader(data), map[string]string{
		"device":       string(device),
		"alarm":        m.Identifier.String(),
		"alarm_number": m.AlarmNumber,
	})
	if err != nil {
		return fmt.Errorf("attach: store %s: %w", key, err)
	}

	s.stats.filesStored.Add(1)
	s.stats.bytesStored.Add(uint64(len(data)))
	s.log.Info("attachment stored", "key", key, "bytes", len(data))

	s.retire(m, name)
	return nil
}

// retire removes a file from its manifest, dropping the manifest once every
// announced file has arrived.
func (s *Server) retire(m *Manifest, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	id := m.Identifier.String()
	live, ok := s.manifests[id]
	if !ok {
		return
	}
	base := path.Base(name)
	remaining := live.Files[:0]
	for _, f := range live.Files {
		if f.Name != base && f.Name != name {
			remaining = append(remaining, f)
		}
	}
	live.Files = remaining
	if len(live.Files) == 0 {
		delete(s.manifests, id)
	}
}

// expire drops manifests and partial files past their deadline.
//
// Not every terminal sends 0x1212, and a device that loses signal mid-upload
// sends nothing at all, so expiry is the only reliable way to reclaim what they
// leave behind.
func (s *Server) expire(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for key, p := range s.partial {
		if now.After(p.deadline) {
			s.held -= int64(len(p.buf))
			delete(s.partial, key)
			s.stats.expired.Add(1)
		}
	}
	for id, m := range s.manifests {
		if now.After(m.ExpiresAt) {
			delete(s.manifests, id)
		}
	}
}

// Expire runs one sweep. Exposed so tests can advance time without waiting.
func (s *Server) Expire(now time.Time) { s.expire(now) }

// sanitise reduces a device-supplied filename to something inert before it
// becomes part of an object key.
func sanitise(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return "attachment.bin"
	}
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	out := b.String()
	const maxName = 128
	if len(out) > maxName {
		out = out[:maxName]
	}
	return out
}
