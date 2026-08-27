package command

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// Locator resolves a device to the gateway instance holding its connection.
type Locator interface {
	Lookup(device jtid.CanonicalID) (gateway.SessionInfo, bool)
}

// Deliverer hands a command to a connection this instance owns.
type Deliverer interface {
	Deliver(device jtid.CanonicalID, commandID string, body jt808.Body) bool
}

// Router forwards a command to another gateway instance.
//
// In a single-instance deployment this is nil and a command for a device owned
// elsewhere is refused. The Redis Streams implementation slots in here without
// the dispatcher changing.
type Router interface {
	Route(ctx context.Context, gatewayID string, cmd *Command) error
}

// Store persists commands for audit.
//
// A command is persisted before dispatch, so a gateway crash cannot silently
// lose one and the API can report an honest state rather than guessing.
type Store interface {
	Save(ctx context.Context, cmd *Command) error
	Update(ctx context.Context, cmd *Command) error
}

// Config parameterises a Dispatcher.
type Config struct {
	// Timeout is how long to wait for an acknowledgement.
	Timeout time.Duration
	// MaxInFlight bounds concurrent unacknowledged commands. Without a bound,
	// a stuck fleet would accumulate correlation entries until the process died.
	MaxInFlight int
	// SweepInterval is how often deadlines are checked.
	SweepInterval time.Duration
}

// DefaultConfig is a starting point.
func DefaultConfig() Config {
	return Config{
		Timeout:       30 * time.Second,
		MaxInFlight:   10000,
		SweepInterval: time.Second,
	}
}

// Dispatcher issues commands and correlates acknowledgements.
type Dispatcher struct {
	cfg     Config
	locator Locator
	local   Deliverer
	router  Router
	store   Store
	log     *slog.Logger
	now     func() time.Time
	// gatewayID is this instance's identifier, used to decide whether a
	// command can be delivered locally or must be routed.
	gatewayID string

	mu sync.Mutex
	// byID holds every command not yet in a terminal state.
	byID map[string]*Command
	// byCorrelation maps what a terminal will echo back onto the command.
	// Populated when the message is written, not when it is accepted, because
	// the serial is only assigned at write time.
	byCorrelation map[correlationKey]*Command

	waiters map[string]chan *Command

	stopOnce sync.Once
	stop     chan struct{}
	wg       sync.WaitGroup
}

// Options bundles a Dispatcher's dependencies.
type Options struct {
	Locator   Locator
	Local     Deliverer
	Router    Router
	Store     Store
	Logger    *slog.Logger
	GatewayID string
	Now       func() time.Time
}

// New constructs a Dispatcher and starts its deadline sweeper.
func New(cfg Config, opts Options) *Dispatcher {
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultConfig().Timeout
	}
	if cfg.MaxInFlight <= 0 {
		cfg.MaxInFlight = DefaultConfig().MaxInFlight
	}
	if cfg.SweepInterval <= 0 {
		cfg.SweepInterval = DefaultConfig().SweepInterval
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}

	d := &Dispatcher{
		cfg: cfg, locator: opts.Locator, local: opts.Local, router: opts.Router,
		store: opts.Store, log: log, now: now, gatewayID: opts.GatewayID,
		byID:          make(map[string]*Command),
		byCorrelation: make(map[correlationKey]*Command),
		waiters:       make(map[string]chan *Command),
		stop:          make(chan struct{}),
	}
	d.wg.Add(1)
	go d.sweep()
	return d
}

// Close stops the sweeper.
func (d *Dispatcher) Close() error {
	d.stopOnce.Do(func() { close(d.stop) })
	d.wg.Wait()
	return nil
}

// InFlight reports how many commands are awaiting acknowledgement.
func (d *Dispatcher) InFlight() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.byID)
}

// Send dispatches a command and returns immediately with its identifier.
//
// The command is persisted before it reaches a socket, so a crash between the
// two leaves an auditable record rather than a silent loss.
func (d *Dispatcher) Send(ctx context.Context, device jtid.CanonicalID, body jt808.Body, source Source) (*Command, error) {
	now := d.now()
	cmd := &Command{
		ID:          newID(),
		Device:      device,
		MsgID:       body.MsgID(),
		Body:        body,
		Source:      source,
		State:       StatePending,
		Destructive: IsDestructive(body),
		IssuedAt:    now,
		Deadline:    now.Add(d.cfg.Timeout),
	}

	info, online := d.locator.Lookup(device)
	if !online {
		cmd.State = StateFailed
		cmd.Err = ErrDeviceOffline.Error()
		cmd.CompletedAt = now
		d.persist(ctx, cmd, true)
		return cmd, ErrDeviceOffline
	}
	cmd.GatewayID = info.GatewayID

	d.mu.Lock()
	if len(d.byID) >= d.cfg.MaxInFlight {
		d.mu.Unlock()
		cmd.State = StateFailed
		cmd.Err = "in-flight limit reached"
		cmd.CompletedAt = now
		d.persist(ctx, cmd, true)
		return cmd, fmt.Errorf("command: in-flight limit of %d reached", d.cfg.MaxInFlight)
	}
	d.byID[cmd.ID] = cmd
	d.mu.Unlock()

	d.persist(ctx, cmd, false)

	if err := d.dispatch(ctx, cmd, info); err != nil {
		d.finish(ctx, cmd, StateFailed, 0, err.Error())
		return cmd, err
	}
	return cmd, nil
}

// dispatch hands the command to whichever instance owns the connection.
func (d *Dispatcher) dispatch(ctx context.Context, cmd *Command, info gateway.SessionInfo) error {
	if info.GatewayID == d.gatewayID && d.local != nil {
		if !d.local.Deliver(cmd.Device, cmd.ID, cmd.Body) {
			return ErrDeviceOffline
		}
		return nil
	}
	if d.router == nil {
		return fmt.Errorf("%w: device is on %s, this is %s", ErrUnroutable, info.GatewayID, d.gatewayID)
	}
	return d.router.Route(ctx, info.GatewayID, cmd)
}

// Wait blocks until a command reaches a terminal state or ctx is done.
func (d *Dispatcher) Wait(ctx context.Context, id string) (*Command, error) {
	d.mu.Lock()
	cmd, ok := d.byID[id]
	if !ok {
		d.mu.Unlock()
		return nil, ErrNotFound
	}
	if cmd.State.Terminal() {
		d.mu.Unlock()
		return cmd, nil
	}
	ch, ok := d.waiters[id]
	if !ok {
		ch = make(chan *Command, 1)
		d.waiters[id] = ch
	}
	d.mu.Unlock()

	select {
	case done := <-ch:
		return done, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Sent implements [gateway.CommandSink]. The gateway calls it once a message
// has been written, supplying the serial and epoch the terminal will echo.
func (d *Dispatcher) Sent(ctx context.Context, ev gateway.CommandSent) {
	d.mu.Lock()
	cmd, ok := d.byID[ev.CommandID]
	if !ok {
		d.mu.Unlock()
		return
	}
	cmd.State = StateSent
	cmd.SentAt = d.now()
	cmd.Serial = ev.Serial
	cmd.Epoch = ev.Epoch
	d.byCorrelation[correlationKey{device: ev.Device, serial: ev.Serial, epoch: ev.Epoch}] = cmd
	d.mu.Unlock()

	d.persist(ctx, cmd, true)
}

// Complete implements [gateway.CommandSink]. It resolves an acknowledgement
// back to the command that produced it.
func (d *Dispatcher) Complete(ctx context.Context, res gateway.CommandResult) {
	d.mu.Lock()
	var cmd *Command
	if res.CommandID != "" {
		cmd = d.byID[res.CommandID]
	}
	if cmd == nil {
		cmd = d.byCorrelation[correlationKey{device: res.Device, serial: res.Serial, epoch: res.Epoch}]
	}
	if cmd == nil && res.AnswersMsgID != 0 {
		cmd = d.oldestInFlightLocked(res.Device, res.AnswersMsgID)
	}
	d.mu.Unlock()

	if cmd == nil {
		// An acknowledgement with no matching command is ordinary: the
		// terminal is answering something this instance did not send, such as
		// a message from before a restart. Counted, not treated as an error.
		d.log.Debug("unmatched acknowledgement",
			"serial", res.Serial, "epoch", res.Epoch)
		return
	}
	if res.Response != nil {
		// Attached under the same lock that checks the command is still live.
		// Writing it separately raced the sweeper: expire() can finish the same
		// command and hand it to persist() with the lock released, so the audit
		// encoder reads every field while this writes one — and the answer is
		// dropped anyway, because finish() then sees a terminal state.
		d.mu.Lock()
		if cmd.State.Terminal() {
			d.mu.Unlock()
			d.log.Debug("answer arrived after the command was given up on",
				"command", cmd.ID, "state", cmd.State.String())
			return
		}
		cmd.Response = res.Response
		d.mu.Unlock()

		d.finish(ctx, cmd, StateAcked, res.Result, "")
		return
	}

	// A general response to a command that declares its own answer means the
	// terminal received it, not that it answered.
	//
	// A conforming terminal acknowledges first and answers second, so
	// finishing here would complete the command a few milliseconds before the
	// thing that was asked for arrived — returning "it worked" and discarding
	// the answer. The declared acknowledgement comes from messages.yaml, so
	// this cannot drift from the protocol table.
	//
	// A non-OK result is final either way: a terminal that refused the command
	// is not about to answer it.
	if res.Result == ResultOK && expectsAnswer(cmd.MsgID) {
		// The terminal has it, so the deadline that mattered — will this reach
		// the device — has already been met. What remains is the work, and for
		// an upgrade that is a flash write and a reboot, and for a file upload
		// a whole video over 4G. Both answer long after any request timeout.
		//
		// Extending on the acknowledgement rather than lengthening the timeout
		// for everyone keeps a command that never reached its device failing
		// fast, which is the case an operator needs told quickly.
		d.mu.Lock()
		cmd.State = StateSent
		if grace := answerGrace(cmd.MsgID); grace > 0 {
			cmd.Deadline = d.now().Add(grace)
		}
		deadline := cmd.Deadline
		d.mu.Unlock()

		d.log.Debug("acknowledged; waiting for the answer",
			"command", cmd.ID, "msg", cmd.MsgID.String(), "until", deadline)
		return
	}

	d.finish(ctx, cmd, StateAcked, res.Result, "")
}

// ResultOK mirrors jt808.ResultOK, so this package's control flow reads
// without a protocol import at every branch.
const ResultOK = 0

// answerGrace is how long a command may take to produce its answer, once the
// terminal has acknowledged receiving it.
//
// Zero means the answer is a round trip and the original deadline stands. The
// two that are not round trips are the two that do real work first: an upgrade
// writes flash and reboots, and a file upload moves a video over a link that is
// also carrying live telemetry.
//
// These are ceilings on how long the platform will wait before calling it lost,
// not estimates. docs/04-operations/firmware-upgrade.md has the transfer
// arithmetic they come from.
func answerGrace(id jt808.MsgID) time.Duration {
	//exhaustive:ignore // two identifiers do work before answering; the rest
	// answer as a round trip and keep the request deadline.
	switch id {
	case jt808.MsgUpgradePackage:
		return 30 * time.Minute
	case jt808.MsgFileUploadRequest:
		return 60 * time.Minute
	default:
		return 0
	}
}

// expectsAnswer reports whether a command is answered by a message of its own
// rather than by the general response.
func expectsAnswer(id jt808.MsgID) bool {
	meta, ok := jt808.Meta(id)
	return ok && meta.Ack != 0
}

// oldestInFlightLocked finds the longest-waiting unfinished command of one
// identifier for one device.
//
// This is the fallback for replies that echo no serial. It scans rather than
// indexing because the set it scans is the commands in flight for this
// instance, which is bounded by the dispatcher's own limits and is small: a
// second index would cost more to keep correct than the scan costs to run.
//
// Oldest rather than newest, because commands of one identifier to one device
// are answered in the order they were sent, and matching the newest would pair
// every reply with the wrong request whenever two were outstanding.
//
// Callers hold d.mu.
func (d *Dispatcher) oldestInFlightLocked(device jtid.CanonicalID, msgID jt808.MsgID) *Command {
	var best *Command
	for _, cmd := range d.byID {
		if cmd.Device != device || cmd.MsgID != msgID || cmd.State.Terminal() {
			continue
		}
		if best == nil || cmd.IssuedAt.Before(best.IssuedAt) {
			best = cmd
		}
	}
	return best
}

// finish moves a command to a terminal state exactly once.
func (d *Dispatcher) finish(ctx context.Context, cmd *Command, state State, result uint8, errMsg string) {
	d.mu.Lock()
	if cmd.State.Terminal() {
		d.mu.Unlock()
		return
	}
	cmd.State = state
	cmd.Result = result
	cmd.Err = errMsg
	cmd.CompletedAt = d.now()
	// The body can be large — a parameter set, a text message — and is of no
	// further use once the command has completed.
	cmd.Body = nil

	delete(d.byID, cmd.ID)
	delete(d.byCorrelation, correlationKey{device: cmd.Device, serial: cmd.Serial, epoch: cmd.Epoch})
	if ch, ok := d.waiters[cmd.ID]; ok {
		delete(d.waiters, cmd.ID)
		ch <- cmd
		close(ch)
	}
	d.mu.Unlock()

	d.persist(ctx, cmd, true)
}

// sweep expires commands whose deadline has passed.
func (d *Dispatcher) sweep() {
	defer d.wg.Done()
	ticker := time.NewTicker(d.cfg.SweepInterval)
	defer ticker.Stop()

	for {
		select {
		case <-d.stop:
			return
		case <-ticker.C:
			d.expire()
		}
	}
}

// Sweep runs one expiry pass. The background sweeper calls it on a ticker;
// tests drive it directly so a deadline can be crossed without waiting.
func (d *Dispatcher) Sweep() { d.expire() }

func (d *Dispatcher) expire() {
	now := d.now()

	d.mu.Lock()
	var stale []*Command
	for _, cmd := range d.byID {
		if now.After(cmd.Deadline) {
			stale = append(stale, cmd)
		}
	}
	d.mu.Unlock()

	for _, cmd := range stale {
		// A command that never reached the wire expired; one that was sent but
		// unanswered timed out. The distinction matters to whoever is reading
		// the audit trail: the second may still have taken effect.
		state := StateExpired
		if cmd.State == StateSent {
			state = StateTimedOut
		}
		d.finish(context.Background(), cmd, state, 0, "deadline exceeded")
	}
}

// Expire runs one deadline sweep. Exposed so tests can drive time forward
// without waiting for the ticker.
func (d *Dispatcher) Expire() { d.expire() }

func (d *Dispatcher) persist(ctx context.Context, cmd *Command, update bool) {
	if d.store == nil {
		return
	}
	var err error
	if update {
		err = d.store.Update(ctx, cmd)
	} else {
		err = d.store.Save(ctx, cmd)
	}
	if err != nil {
		d.log.Error("command audit write failed", "command", cmd.ID, "err", err)
	}
}

func newID() string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		// A collision would confuse an audit trail rather than corrupt data,
		// and a failing entropy source is not worth aborting a command over.
		return fmt.Sprintf("cmd-fallback-%d", time.Now().UnixNano())
	}
	return "cmd-" + hex.EncodeToString(b)
}
