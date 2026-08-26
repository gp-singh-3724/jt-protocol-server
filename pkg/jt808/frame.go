package jt808

import (
	"bytes"
	"errors"
	"fmt"
)

// Wire-level constants for JT/T 808 framing.
const (
	// Flag delimits frames on the wire.
	Flag byte = 0x7e
	// Esc introduces a two-byte escape sequence.
	Esc byte = 0x7d
	// EscFlag follows Esc to mean a literal Flag byte.
	EscFlag byte = 0x02
	// EscEsc follows Esc to mean a literal Esc byte.
	EscEsc byte = 0x01
)

// DefaultMaxFrameSize bounds the escaped bytes accumulated for a single frame.
// A JT/T 808 body length field is 10 bits, so a legal frame is at most ~1040
// unescaped bytes; doubling that covers a pathological all-escapes body with
// room to spare. Anything larger is a desynchronised stream, not a message.
const DefaultMaxFrameSize = 4096

// Frame-level errors. Callers branch on these, so they are part of the API.
var (
	// ErrFrameTooLarge means the delimiter search exceeded the size bound. The
	// framer discards its buffer and resynchronises at the next Flag byte.
	ErrFrameTooLarge = errors.New("jt808: frame exceeds maximum size")
	// ErrShortFrame means a frame carried too few bytes to hold a checksum.
	ErrShortFrame = errors.New("jt808: frame shorter than minimum length")
	// ErrTrailingEscape means a frame ended midway through an escape sequence.
	ErrTrailingEscape = errors.New("jt808: frame ends with a dangling escape byte")
)

// EscapeError reports an escape byte followed by something other than EscFlag
// or EscEsc. The offset locates the escape byte within the escaped frame.
type EscapeError struct {
	Offset int
	Next   byte
}

func (e *EscapeError) Error() string {
	return fmt.Sprintf("jt808: invalid escape sequence 7d %02x at offset %d", e.Next, e.Offset)
}

// ChecksumError reports a frame whose trailing XOR did not match. Want is the
// value computed over the received bytes; Got is the value the sender supplied.
// Both are retained because the pair is often diagnostic: a Want of zero
// usually means the sender checksummed a different byte range.
type ChecksumError struct {
	Want, Got byte
}

func (e *ChecksumError) Error() string {
	return fmt.Sprintf("jt808: checksum mismatch: computed %02x, frame carries %02x", e.Want, e.Got)
}

// Checksum returns the XOR of every byte in p. JT/T 808 computes this over the
// unescaped header and body, excluding the delimiters and the checksum byte.
func Checksum(p []byte) byte {
	var c byte
	for _, b := range p {
		c ^= b
	}
	return c
}

// AppendEscaped appends p to dst with Flag and Esc bytes escaped.
func AppendEscaped(dst, p []byte) []byte {
	for _, b := range p {
		switch b {
		case Flag:
			dst = append(dst, Esc, EscFlag)
		case Esc:
			dst = append(dst, Esc, EscEsc)
		default:
			dst = append(dst, b)
		}
	}
	return dst
}

// AppendUnescaped appends p to dst with escape sequences resolved. It reports
// an *EscapeError for an unrecognised sequence and ErrTrailingEscape for an
// escape byte at the end of input.
func AppendUnescaped(dst, p []byte) ([]byte, error) {
	for i := 0; i < len(p); i++ {
		b := p[i]
		if b != Esc {
			dst = append(dst, b)
			continue
		}
		if i+1 >= len(p) {
			return dst, ErrTrailingEscape
		}
		switch p[i+1] {
		case EscFlag:
			dst = append(dst, Flag)
		case EscEsc:
			dst = append(dst, Esc)
		default:
			return dst, &EscapeError{Offset: i, Next: p[i+1]}
		}
		i++
	}
	return dst, nil
}

// AppendFrame appends a complete on-the-wire frame for payload — the unescaped
// header and body — to dst. It computes the checksum, escapes the result, and
// wraps it in delimiters. payload is not retained.
func AppendFrame(dst, payload []byte) []byte {
	dst = append(dst, Flag)
	dst = AppendEscaped(dst, payload)
	dst = AppendEscaped(dst, []byte{Checksum(payload)})
	return append(dst, Flag)
}

// DecodeFrame unescapes one delimited frame body — the bytes a [Framer]
// yields, without the surrounding Flag bytes — verifies its trailing checksum,
// and returns the unescaped header and body.
//
// The returned slice aliases dst when dst has capacity, so callers reusing a
// scratch buffer must consume the result before the next call. Pass a nil dst
// for a freshly allocated result.
func DecodeFrame(dst, escaped []byte) ([]byte, error) {
	unescaped, err := AppendUnescaped(dst, escaped)
	if err != nil {
		return nil, err
	}
	// One byte of payload plus one of checksum is the smallest thing that can
	// be meaningfully wrong; anything shorter is a framing artefact.
	if len(unescaped) < 2 {
		return nil, ErrShortFrame
	}
	body, got := unescaped[:len(unescaped)-1], unescaped[len(unescaped)-1]
	if want := Checksum(body); want != got {
		return nil, &ChecksumError{Want: want, Got: got}
	}
	return body, nil
}

// FramerStats counts what a [Framer] rejected. These map onto the
// decode_errors_total metric taxonomy; see docs/04-operations/observability.md.
type FramerStats struct {
	// Discarded counts bytes dropped while resynchronising — garbage before
	// the first delimiter, or the tail of an oversized frame.
	Discarded uint64
	// Frames counts complete frames yielded.
	Frames uint64
	// Oversize counts frames abandoned for exceeding MaxFrameSize.
	Oversize uint64
}

// Framer splits a byte stream into delimited JT/T 808 frames. It performs no
// unescaping and no checksum verification — pass its output to [DecodeFrame].
//
// Feed may be called with arbitrary chunk boundaries, including boundaries that
// fall inside an escape sequence, and yields exactly the frames present in the
// concatenated stream. A Framer is not safe for concurrent use; in the gateway
// exactly one read goroutine owns each Framer.
type Framer struct {
	// MaxFrameSize bounds accumulated escaped bytes. Zero means
	// DefaultMaxFrameSize.
	MaxFrameSize int

	// A frame that spans Feed calls is assembled in one of two buffers, used
	// alternately. Alternating is what lets a returned frame stay valid for
	// the caller's whole turn: the buffer backing it is not reused until the
	// Feed after next.
	bufs    [2][]byte
	cur     int
	inFrame bool
	stats   FramerStats
}

// NewFramer returns a Framer bounded by maxFrameSize, or by
// DefaultMaxFrameSize when maxFrameSize is not positive.
func NewFramer(maxFrameSize int) *Framer {
	if maxFrameSize <= 0 {
		maxFrameSize = DefaultMaxFrameSize
	}
	return &Framer{MaxFrameSize: maxFrameSize}
}

// Stats returns a snapshot of what this Framer has rejected and yielded.
func (f *Framer) Stats() FramerStats { return f.stats }

// Buffered reports the escaped bytes held for the frame in progress. It never
// exceeds MaxFrameSize, which is what bounds a Framer's memory under a
// desynchronised or hostile stream.
func (f *Framer) Buffered() int { return len(f.bufs[f.cur]) }

// Reset discards any partial frame and returns the Framer to its initial state.
// Statistics are preserved.
func (f *Framer) Reset() {
	f.bufs[f.cur] = f.bufs[f.cur][:0]
	f.inFrame = false
}

func (f *Framer) limit() int {
	if f.MaxFrameSize <= 0 {
		return DefaultMaxFrameSize
	}
	return f.MaxFrameSize
}

// Feed consumes p and returns the frames completed by it. Returned slices alias
// an internal buffer that is reused on the next call, so a caller that retains
// a frame beyond the next Feed must copy it.
//
// A non-nil error means the stream desynchronised: the partial frame was
// dropped and the Framer will resynchronise at the next delimiter. Frames
// completed before the error are still returned, so callers should consume the
// slice regardless of err.
func (f *Framer) Feed(p []byte) ([][]byte, error) {
	var out [][]byte
	limit := f.limit()

	for len(p) > 0 {
		if !f.inFrame {
			i := bytes.IndexByte(p, Flag)
			if i < 0 {
				f.stats.Discarded += uint64(len(p))
				return out, nil
			}
			f.stats.Discarded += uint64(i)
			p = p[i+1:]
			f.inFrame = true
			f.bufs[f.cur] = f.bufs[f.cur][:0]
			continue
		}

		held := len(f.bufs[f.cur])

		i := bytes.IndexByte(p, Flag)
		if i < 0 {
			if held+len(p) > limit {
				f.stats.Discarded += uint64(held + len(p))
				f.stats.Oversize++
				f.Reset()
				return out, ErrFrameTooLarge
			}
			f.bufs[f.cur] = append(f.bufs[f.cur], p...)
			return out, nil
		}

		if held+i > limit {
			f.stats.Discarded += uint64(held + i)
			f.stats.Oversize++
			f.Reset()
			// Leave the delimiter unconsumed: it may open the next good frame.
			return out, ErrFrameTooLarge
		}

		var frame []byte
		switch {
		case held == 0 && i == 0:
			// Consecutive delimiters. Devices emit these as padding and
			// keepalive, so they are skipped rather than reported. The closing
			// delimiter of one frame also opens the next, which is why inFrame
			// stays set.
			p = p[1:]
			continue
		case held == 0:
			// Wholly contained in p, so alias the caller's buffer directly.
			// The doc contract already forbids retaining a frame past the next
			// Feed, which is what makes this safe.
			frame = p[:i]
		default:
			// Spans Feed calls: complete it in the current buffer, then flip so
			// that a later frame in this same Feed cannot overwrite it.
			f.bufs[f.cur] = append(f.bufs[f.cur], p[:i]...)
			frame = f.bufs[f.cur]
			f.cur ^= 1
			f.bufs[f.cur] = f.bufs[f.cur][:0]
		}

		p = p[i+1:]
		f.stats.Frames++
		out = append(out, frame)
	}
	return out, nil
}
