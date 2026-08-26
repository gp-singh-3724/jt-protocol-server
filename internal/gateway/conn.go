package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"runtime/debug"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway/session"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// ErrWriteQueueFull means the terminal is not draining its socket fast enough
// to accept another frame. Commands fail fast on this rather than queueing
// unboundedly; best-effort pushes are dropped and counted.
var ErrWriteQueueFull = errors.New("gateway: write queue full")

// Per-connection sizing. These are fleet-level numbers at 12,500 connections
// per instance, so each is chosen against a memory budget rather than for
// convenience. See internal/gateway/CLAUDE.md.
const (
	// readBufferSize is deliberately small. A 64 KB buffer per connection
	// would be 800 MB per instance for buffers alone; large frames are handled
	// by the framer's own bounded accumulation instead.
	readBufferSize = 4096
	// writeQueueDepth bounds frames awaiting the socket. Beyond this the
	// terminal is not keeping up and queueing further would trade memory for
	// staleness.
	writeQueueDepth = 32
	// eventQueueDepth bounds events awaiting the session loop.
	eventQueueDepth = 16
)

// Conn is one terminal connection: the I/O shell around a session machine.
//
// Three goroutines are involved and their ownership is strict:
//
//   - the reader owns the socket's read side, the framer, and the reassembler
//   - the session loop owns the machine and is the only thing that steps it
//   - the writer owns the socket's write side, and is the ONLY goroutine that
//     ever calls Write on it
//
// The single-writer rule is not a preference. Concurrent writes interleave
// frames and corrupt the stream in ways that look like device faults.
type Conn struct {
	srv  *Server
	conn net.Conn
	log  *slog.Logger

	machine *session.Machine
	framer  *jt808.Framer
	reasm   *jt808.Reassembler

	events chan session.Event
	writes chan []byte

	// timers are owned by the session loop alone.
	timers map[session.TimerID]*time.Timer

	closeOnce sync.Once
	closed    chan struct{}
	// closeReason is written once, by the session loop, before closed is shut.
	closeReason string
}

func newConn(srv *Server, nc net.Conn) (*Conn, error) {
	reasm, err := jt808.NewReassembler(srv.cfg.ReassemblyLimits)
	if err != nil {
		return nil, err
	}
	return &Conn{
		srv:     srv,
		conn:    nc,
		log:     srv.log,
		machine: session.New(srv.cfg.Session),
		framer:  jt808.NewFramer(srv.cfg.MaxFrameSize),
		reasm:   reasm,
		events:  make(chan session.Event, eventQueueDepth),
		writes:  make(chan []byte, writeQueueDepth),
		timers:  make(map[session.TimerID]*time.Timer),
		closed:  make(chan struct{}),
	}, nil
}

// serve runs the connection until it closes. It returns when every goroutine
// it started has finished.
func (c *Conn) serve(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); c.readLoop() }()
	go func() { defer wg.Done(); c.writeLoop() }()

	c.sessionLoop(ctx)

	// The session loop can return with the machine closed but the connection
	// never explicitly shut down — an idle timeout does exactly that. Signal
	// here as well: closing the socket alone unblocks a reader sitting in
	// Read, but not a writer sitting in its select, which would then never
	// exit and would hold Drain open until its deadline.
	c.shutdown("session-ended")
	wg.Wait()

	for _, t := range c.timers {
		t.Stop()
	}
	c.srv.metrics.connClosed(c.closeReason)
}

// readLoop owns the read side of the socket. It never steps the machine and
// never writes: it turns bytes into events and hands them over.
func (c *Conn) readLoop() {
	defer c.emit(session.PeerClosed{})

	buf := make([]byte, readBufferSize)
	for {
		n, err := c.conn.Read(buf)
		if n > 0 {
			if !c.consume(buf[:n]) {
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) && !isClosed(err) {
				c.log.Debug("read failed", "err", err)
			}
			return
		}
	}
}

// consume feeds bytes through framing, decoding and reassembly. It returns
// false when the connection should stop being read.
func (c *Conn) consume(b []byte) bool {
	frames, err := c.framer.Feed(b)
	if err != nil {
		// A desynchronised stream is recoverable: the framer resynchronises at
		// the next delimiter. Count it and keep reading.
		c.srv.metrics.decodeError("framing")
		c.log.Debug("framing error", "err", err)
	}

	now := c.srv.now()
	for _, raw := range frames {
		payload, err := jt808.DecodeFrame(nil, raw)
		if err != nil {
			c.srv.metrics.decodeError(classifyDecodeError(err))
			continue
		}
		if c.srv.wirelog != nil {
			c.srv.wirelog.Record(c.machine.WireID(), true, payload, now)
		}

		msg, err := jt808.Decode(payload, c.srv.cfg.Codec)
		if err != nil {
			c.srv.metrics.decodeError(classifyDecodeError(err))
			c.log.Debug("decode failed", "err", err)
			continue
		}

		if msg.Header.Subpackage {
			joined, done, err := c.reasm.Accept(msg.Header, msg.Raw, now)
			if err != nil {
				c.srv.metrics.decodeError("subpackage")
				continue
			}
			if !done {
				continue
			}
			// The reassembled body is decoded as though it had arrived whole.
			whole := msg.Header
			whole.Subpackage = false
			complete, err := jt808.Decode(rebuild(whole, joined), c.srv.cfg.Codec)
			if err != nil {
				c.srv.metrics.decodeError("subpackage-body")
				continue
			}
			msg = complete
		}

		c.srv.metrics.frame(msg.Header.MsgID)
		if !c.emit(session.FrameReceived{Msg: msg, At: now}) {
			return false
		}
	}
	return true
}

// rebuild re-encodes a reassembled message so it can go through the ordinary
// decode path. Doing it this way keeps exactly one body-decoding code path,
// rather than a second one that only reassembled messages exercise.
func rebuild(h jt808.Header, body []byte) []byte {
	payload, err := jt808.AppendHeader(nil, h, body)
	if err != nil {
		return nil
	}
	return payload
}

// sessionLoop owns the machine. It is the only goroutine that steps it, which
// is why the machine needs no lock.
func (c *Conn) sessionLoop(ctx context.Context) {
	c.execute(ctx, c.machine.Start())

	for {
		select {
		case <-ctx.Done():
			c.execute(ctx, c.machine.Step(session.DrainRequested{Grace: c.srv.cfg.DrainGrace}))
			return
		case ev := <-c.events:
			c.execute(ctx, c.step(ev))
			if c.machine.State() == session.StateClosed {
				return
			}
		case <-c.closed:
			return
		}
	}
}

// step runs the machine under panic recovery.
//
// One malformed frame reaching a handler bug must not take down the 12,500
// sessions sharing this instance. Recovery drops this connection and keeps the
// process; the frame is logged at debug level only, since it may contain
// personal data.
func (c *Conn) step(ev session.Event) (acts []session.Action) {
	defer func() {
		if r := recover(); r != nil {
			c.srv.metrics.panicked()
			c.log.Error("handler panicked; dropping connection",
				"panic", r, "stack", string(debug.Stack()))
			acts = []session.Action{session.Close{Reason: "panic"}}
		}
	}()
	return c.machine.Step(ev)
}

// emit hands an event to the session loop. It reports false when the
// connection is closing.
func (c *Conn) emit(ev session.Event) bool {
	select {
	case c.events <- ev:
		return true
	case <-c.closed:
		return false
	}
}

// writeLoop owns the write side of the socket. Nothing else writes to it.
func (c *Conn) writeLoop() {
	for {
		select {
		case frame := <-c.writes:
			if c.srv.cfg.WriteTimeout > 0 {
				_ = c.conn.SetWriteDeadline(time.Now().Add(c.srv.cfg.WriteTimeout))
			}
			if _, err := c.conn.Write(frame); err != nil {
				if !isClosed(err) {
					c.log.Debug("write failed", "err", err)
				}
				c.shutdown("write-failed")
				return
			}
		case <-c.closed:
			return
		}
	}
}

// enqueue offers a frame to the writer. It never blocks: a terminal that is not
// draining its socket must not be able to stall the session loop.
func (c *Conn) enqueue(frame []byte) error {
	select {
	case c.writes <- frame:
		return nil
	case <-c.closed:
		return net.ErrClosed
	default:
		c.srv.metrics.writeDropped()
		return ErrWriteQueueFull
	}
}

func (c *Conn) shutdown(reason string) {
	c.closeOnce.Do(func() {
		c.closeReason = reason
		close(c.closed)
		_ = c.conn.Close()
	})
}

func isClosed(err error) bool {
	return errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}

// classifyDecodeError maps an error onto a low-cardinality metric label. The
// label set must stay small and fixed — see invariant 13.
func classifyDecodeError(err error) string {
	var checksum *jt808.ChecksumError
	var escape *jt808.EscapeError
	var version *jt808.VersionMismatchError
	var field *jt808.FieldError

	switch {
	case errors.As(err, &checksum):
		return "checksum"
	case errors.As(err, &escape):
		return "escape"
	case errors.As(err, &version):
		return "version-mismatch"
	case errors.As(err, &field):
		return "field-range"
	case errors.Is(err, jt808.ErrTruncated), errors.Is(err, jt808.ErrShortFrame),
		errors.Is(err, jt808.ErrShortHeader):
		return "truncated"
	case errors.Is(err, jt808.ErrInvalidBCD):
		return "bcd"
	case errors.Is(err, jt808.ErrEncrypted):
		return "encrypted"
	case errors.Is(err, jt808.ErrFrameTooLarge):
		return "oversize"
	default:
		return "other"
	}
}

func (c *Conn) String() string {
	return fmt.Sprintf("conn(%s)", c.conn.RemoteAddr())
}
