package command_test

import (
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

func TestCompletionCarriesTheTerminalsAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, testConfig())

	cmd, err := h.d.Send(ctx, device, &jt808.QueryParams{}, command.SourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: cmd.ID, Device: device, Serial: 7, Epoch: 0})

	answer := &jt808.QueryParamsResp{
		AckSerial: 7,
		Params:    []jt808.Param{{ID: jt808.ParamDefaultInterval, Value: []byte{0, 0, 0, 10}}},
	}
	h.d.Complete(ctx, gateway.CommandResult{
		Device: device, Serial: 7, Epoch: 0, Result: jt808.ResultOK, Response: answer,
	})

	got, ok := h.store.Get(cmd.ID)
	if !ok {
		t.Fatal("command vanished from the store")
	}
	if got.Response != answer {
		t.Fatalf("stored response is %v, want the decoded reply", got.Response)
	}
}

func TestASeriallessReplyMatchesTheOldestCommandOfThatKind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, testConfig())

	// Two attribute queries outstanding for one device. The terminal's answer
	// echoes no serial, so the only defensible pairing is with the older one:
	// a terminal answers in the order it was asked, and matching the newer
	// would mis-pair every reply whenever two are in flight.
	first, err := h.d.Send(ctx, device, &jt808.QueryAttributes{}, command.SourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	h.advance(time.Second)
	second, err := h.d.Send(ctx, device, &jt808.QueryAttributes{}, command.SourceAPI)
	if err != nil {
		t.Fatal(err)
	}

	h.d.Complete(ctx, gateway.CommandResult{
		Device:       device,
		Result:       jt808.ResultOK,
		Response:     &jt808.QueryAttributesResp{FirmwareVersion: "2.3.11"},
		AnswersMsgID: jt808.MsgQueryAttributes,
	})

	got, _ := h.store.Get(first.ID)
	if !got.State.Terminal() {
		t.Error("the older query was left in flight")
	}
	still, _ := h.store.Get(second.ID)
	if still.State.Terminal() {
		t.Error("one reply completed both queries")
	}
}

func TestASeriallessReplyForNoCommandIsHarmless(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, testConfig())

	// A driver inserting a card produces 0x0702 with nothing waiting on it,
	// which is the ordinary case rather than an error.
	h.d.Complete(ctx, gateway.CommandResult{
		Device:       device,
		Result:       jt808.ResultOK,
		Response:     &jt808.DriverIdentity{State: jt808.DriverCardInserted},
		AnswersMsgID: jt808.MsgQueryDriverIdentity,
	})

	if n := h.d.InFlight(); n != 0 {
		t.Errorf("InFlight() = %d, want 0", n)
	}
}

func TestASeriallessReplyDoesNotMatchAnotherDevicesCommand(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, testConfig())

	cmd, err := h.d.Send(ctx, device, &jt808.QueryAttributes{}, command.SourceAPI)
	if err != nil {
		t.Fatal(err)
	}

	h.d.Complete(ctx, gateway.CommandResult{
		Device:       "999999999999999",
		Result:       jt808.ResultOK,
		Response:     &jt808.QueryAttributesResp{},
		AnswersMsgID: jt808.MsgQueryAttributes,
	})

	got, _ := h.store.Get(cmd.ID)
	if got.State.Terminal() {
		t.Fatal("a reply from one device completed another device's command")
	}
}

func TestAQueryIsNotFinishedByItsAcknowledgement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, testConfig())

	// A conforming terminal acknowledges first and answers second. Finishing on
	// the acknowledgement completes the command a few milliseconds before the
	// thing that was asked for arrives, returning "it worked" and discarding
	// the answer.
	cmd, err := h.d.Send(ctx, device, &jt808.QueryParams{}, command.SourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: cmd.ID, Device: device, Serial: 11})

	h.d.Complete(ctx, gateway.CommandResult{
		Device: device, Serial: 11, Result: jt808.ResultOK,
	})
	if got, _ := h.store.Get(cmd.ID); got.State.Terminal() {
		t.Fatal("a bare acknowledgement finished a query")
	}

	answer := &jt808.QueryParamsResp{AckSerial: 11}
	h.d.Complete(ctx, gateway.CommandResult{
		Device: device, Serial: 11, Result: jt808.ResultOK, Response: answer,
	})

	got, _ := h.store.Get(cmd.ID)
	if !got.State.Terminal() {
		t.Fatal("the answer did not finish the query")
	}
	if got.Response != answer {
		t.Errorf("stored response is %v, want the answer", got.Response)
	}
}

func TestARefusedQueryIsFinishedImmediately(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newHarness(t, testConfig())

	cmd, err := h.d.Send(ctx, device, &jt808.QueryParams{}, command.SourceAPI)
	if err != nil {
		t.Fatal(err)
	}
	h.d.Sent(ctx, gateway.CommandSent{CommandID: cmd.ID, Device: device, Serial: 12})

	// A terminal that refused the command is not about to answer it. Waiting
	// for an answer that will never come turns a clear refusal into a timeout.
	h.d.Complete(ctx, gateway.CommandResult{
		Device: device, Serial: 12, Result: jt808.ResultFailure,
	})

	got, _ := h.store.Get(cmd.ID)
	if !got.State.Terminal() {
		t.Fatal("a refusal left the command in flight")
	}
	if got.OK() {
		t.Error("a refused command reports OK")
	}
}
