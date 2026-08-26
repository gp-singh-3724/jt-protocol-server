package jt1078_test

import (
	"bytes"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt1078"
)

func pkt(dt jt1078.DataType, frag jt1078.Fragment, payload []byte) *jt1078.Packet {
	return &jt1078.Packet{
		PayloadType: jt1078.PayloadH264, SIM: testSIM, Channel: 1,
		DataType: dt, Fragment: frag, Timestamp: 1756300000000, Payload: payload,
	}
}

func TestAssemblerJoinsFragments(t *testing.T) {
	a := jt1078.NewAssembler(jt1078.DefaultAssemblerLimits)

	if _, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentFirst, []byte("aaa"))); done {
		t.Fatal("first fragment completed a frame")
	}
	if _, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentMiddle, []byte("bbb"))); done {
		t.Fatal("middle fragment completed a frame")
	}
	frame, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentLast, []byte("ccc")))
	if !done {
		t.Fatal("last fragment did not complete the frame")
	}
	if string(frame.Data) != "aaabbbccc" {
		t.Errorf("Data = %q, want %q", frame.Data, "aaabbbccc")
	}
	if frame.Packets != 3 {
		t.Errorf("Packets = %d, want 3", frame.Packets)
	}
	if !frame.Keyframe() {
		t.Error("an assembled I frame did not report as a keyframe")
	}
	if a.Pending() != 0 || a.Bytes() != 0 {
		t.Errorf("after completion: pending=%d bytes=%d, want 0/0", a.Pending(), a.Bytes())
	}
}

func TestAssemblerPassesWholeFrames(t *testing.T) {
	a := jt1078.NewAssembler(jt1078.DefaultAssemblerLimits)
	frame, done := a.Accept(pkt(jt1078.DataVideoP, jt1078.FragmentWhole, []byte("complete")))
	if !done {
		t.Fatal("a whole-frame packet did not produce a frame")
	}
	if !bytes.Equal(frame.Data, []byte("complete")) {
		t.Errorf("Data = %q", frame.Data)
	}
}

// TestAssemblerDropsInterruptedFrames covers a lost tail. Concatenating the
// remains onto the next frame would hand a decoder something that looks valid
// and decodes to garbage, which is worse than handing it nothing.
func TestAssemblerDropsInterruptedFrames(t *testing.T) {
	a := jt1078.NewAssembler(jt1078.DefaultAssemblerLimits)

	a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentFirst, []byte("orphaned")))
	// A new frame begins before the previous one ended.
	a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentFirst, []byte("fresh")))
	frame, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentLast, []byte("-end")))

	if !done {
		t.Fatal("the second frame never completed")
	}
	if string(frame.Data) != "fresh-end" {
		t.Errorf("Data = %q, want %q — the abandoned frame leaked into this one", frame.Data, "fresh-end")
	}
	if a.Stats().Dropped != 1 {
		t.Errorf("Stats().Dropped = %d, want 1", a.Stats().Dropped)
	}
}

// TestAssemblerIgnoresContinuationWithoutStart covers the state after a resync,
// where the beginning of a frame was discarded.
func TestAssemblerIgnoresContinuationWithoutStart(t *testing.T) {
	a := jt1078.NewAssembler(jt1078.DefaultAssemblerLimits)

	if _, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentMiddle, []byte("orphan"))); done {
		t.Fatal("a continuation with no beginning produced a frame")
	}
	if _, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentLast, []byte("tail"))); done {
		t.Fatal("a tail with no beginning produced a frame")
	}
	if a.Stats().OutOfOrder != 2 {
		t.Errorf("Stats().OutOfOrder = %d, want 2", a.Stats().OutOfOrder)
	}
}

func TestAssemblerBoundsFrameSize(t *testing.T) {
	a := jt1078.NewAssembler(jt1078.AssemblerLimits{MaxFrameBytes: 64, MaxPendingFrames: 4})

	a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentFirst, bytes.Repeat([]byte{0x41}, 40)))
	if _, done := a.Accept(pkt(jt1078.DataVideoI, jt1078.FragmentMiddle, bytes.Repeat([]byte{0x42}, 40))); done {
		t.Fatal("an oversized frame completed")
	}
	if a.Stats().Oversized != 1 {
		t.Errorf("Stats().Oversized = %d, want 1", a.Stats().Oversized)
	}
	if a.Bytes() != 0 {
		t.Errorf("Bytes() = %d after dropping an oversized frame, want 0", a.Bytes())
	}
}

func TestAssemblerSeparatesChannels(t *testing.T) {
	a := jt1078.NewAssembler(jt1078.DefaultAssemblerLimits)

	ch1 := pkt(jt1078.DataVideoI, jt1078.FragmentFirst, []byte("front-"))
	ch2 := pkt(jt1078.DataVideoI, jt1078.FragmentFirst, []byte("cabin-"))
	ch2.Channel = 2
	a.Accept(ch1)
	a.Accept(ch2)

	end2 := pkt(jt1078.DataVideoI, jt1078.FragmentLast, []byte("view"))
	end2.Channel = 2
	frame, done := a.Accept(end2)
	if !done {
		t.Fatal("channel 2 did not complete")
	}
	if string(frame.Data) != "cabin-view" {
		t.Errorf("Data = %q — channels were interleaved", frame.Data)
	}
	if frame.Channel != 2 {
		t.Errorf("Channel = %d, want 2", frame.Channel)
	}
	if a.Pending() != 1 {
		t.Errorf("Pending() = %d, want 1 for the still-open channel", a.Pending())
	}
}

func TestReaderSplitsStream(t *testing.T) {
	var stream []byte
	want := []string{"first", "second", "third"}
	for i, s := range want {
		p := pkt(jt1078.DataVideoP, jt1078.FragmentWhole, []byte(s))
		p.Sequence = uint16(i)
		w, err := jt1078.Append(nil, p)
		if err != nil {
			t.Fatalf("Append() error = %v", err)
		}
		stream = append(stream, w...)
	}

	// Feed the stream in awkward chunks, including boundaries inside headers.
	r := jt1078.NewReader(0)
	var got []string
	for i := 0; i < len(stream); i += 7 {
		end := min(i+7, len(stream))
		packets, err := r.Feed(stream[i:end])
		if err != nil {
			t.Fatalf("Feed() error = %v", err)
		}
		for _, p := range packets {
			got = append(got, string(p.Payload))
		}
	}

	if len(got) != len(want) {
		t.Fatalf("recovered %d packets, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("packet %d = %q, want %q", i, got[i], want[i])
		}
	}
}

// TestReaderResynchronises covers the only recovery this transport offers.
// Unlike JT/T 808 there are no delimiters, so a stream that loses alignment can
// only be recovered by scanning for the next frame marker.
func TestReaderResynchronises(t *testing.T) {
	good, err := jt1078.Append(nil, pkt(jt1078.DataVideoI, jt1078.FragmentWhole, []byte("recovered")))
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	stream := append([]byte("garbage that is not a media packet at all"), good...)

	r := jt1078.NewReader(0)
	packets, err := r.Feed(stream)
	if err != nil {
		t.Fatalf("Feed() error = %v", err)
	}
	if len(packets) != 1 {
		t.Fatalf("recovered %d packets, want 1", len(packets))
	}
	if string(packets[0].Payload) != "recovered" {
		t.Errorf("Payload = %q", packets[0].Payload)
	}
	if r.Stats().Discarded == 0 {
		t.Error("Stats().Discarded = 0; the leading garbage was not counted")
	}
}

// TestReaderBoundsMemory covers the memory-exhaustion case: a header that
// declares a large payload and then never delivers it. Across many concurrent
// streams an unbounded reader would be a way to exhaust the relay from the
// device side.
func TestReaderBoundsMemory(t *testing.T) {
	const limit = 512

	// A well-formed video header claiming 4000 bytes of payload.
	header, err := jt1078.Append(nil, pkt(jt1078.DataVideoI, jt1078.FragmentWhole, nil))
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	header[jt1078.HeaderLenVideo-2] = 4000 >> 8
	header[jt1078.HeaderLenVideo-1] = 4000 & 0xff

	r := jt1078.NewReader(limit)
	if _, err := r.Feed(header); err != nil {
		t.Fatalf("Feed(header) error = %v", err)
	}

	var lastErr error
	for range 20 {
		if _, err := r.Feed(bytes.Repeat([]byte{0x41}, 64)); err != nil {
			lastErr = err
		}
		if got := r.Buffered(); got > limit+64 {
			t.Fatalf("Buffered() = %d, beyond the limit %d", got, limit)
		}
	}
	if lastErr == nil {
		t.Error("a payload that never arrived produced no error; the buffer was unbounded")
	}
	// Up to three bytes may remain: that is how a marker split across two
	// reads is recognised, and it is bounded by construction.
	if got := r.Buffered(); got >= len(jt1078.Magic) {
		t.Errorf("Buffered() = %d after giving up, want less than a marker's width", got)
	}
}

// TestReaderAcceptsEmptyPayload documents that a zero-length payload is legal.
// Terminals emit these as keepalives on an idle channel.
func TestReaderAcceptsEmptyPayload(t *testing.T) {
	wire, err := jt1078.Append(nil, pkt(jt1078.DataVideoP, jt1078.FragmentWhole, nil))
	if err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	r := jt1078.NewReader(0)
	packets, err := r.Feed(wire)
	if err != nil {
		t.Fatalf("Feed() error = %v", err)
	}
	if len(packets) != 1 {
		t.Fatalf("recovered %d packets, want 1", len(packets))
	}
	if len(packets[0].Payload) != 0 {
		t.Errorf("Payload has %d bytes, want 0", len(packets[0].Payload))
	}
}
