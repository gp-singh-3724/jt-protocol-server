package redis_test

import (
	"context"
	"testing"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/gateway"
	redisstore "github.com/gurpreetsingh/jt-protocol-server/internal/store/redis"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// A command's outcome has to cross a process boundary. The command stream runs
// one way — an issuer routes to whichever gateway holds the socket — and until
// this channel existed nothing came back: the gateway delivered the command,
// the terminal executed it, and the issuer waited out its deadline and reported
// a timeout for something that worked.

func TestAnOutcomeReachesTheInstanceThatIssuedTheCommand(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)

	results := redisstore.NewResults(client, redisstore.ResultOptions{BlockFor: 50 * time.Millisecond})
	sender := results.NewSender(func(string, string) string { return "api-abcd1234" })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	got := make(chan gateway.CommandResult, 4)
	go func() {
		_ = results.Consume(ctx, "api-abcd1234", func(_ gateway.CommandSent, r gateway.CommandResult, complete bool) {
			if complete {
				got <- r
			}
		})
	}()

	// Let the consumer resolve its starting position before anything is
	// written. It starts at the stream's current end, so a result written
	// first would be skipped — the same trade the command stream makes, and
	// the reason a result produced while its issuer was restarting is lost.
	time.Sleep(150 * time.Millisecond)

	answer := &jt808.QueryParamsResp{
		AckSerial: 7,
		Params:    []jt808.Param{{ID: jt808.ParamHeartbeatInterval, Value: []byte{0, 0, 0, 30}}},
	}
	sender.Complete(ctx, gateway.CommandResult{
		CommandID: "cmd-1", Device: "861234567890123",
		Serial: 7, Result: jt808.ResultOK, Response: answer,
	})

	select {
	case r := <-got:
		if r.CommandID != "cmd-1" {
			t.Errorf("command id = %q", r.CommandID)
		}
		// The answer has to survive the crossing, not just the outcome. A
		// query that completes with an empty response is the same as a
		// timeout to whoever asked.
		resp, ok := r.Response.(*jt808.QueryParamsResp)
		if !ok {
			t.Fatalf("response is %T, want *jt808.QueryParamsResp", r.Response)
		}
		if len(resp.Params) != 1 || resp.Params[0].ID != jt808.ParamHeartbeatInterval {
			t.Errorf("params did not survive: %+v", resp.Params)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the outcome never arrived")
	}
}

func TestASeriallessAnswerKeepsTheCommandItNames(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)

	results := redisstore.NewResults(client, redisstore.ResultOptions{BlockFor: 50 * time.Millisecond})
	sender := results.NewSender(func(string, string) string { return "api-1" })

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	got := make(chan gateway.CommandResult, 1)
	go func() {
		_ = results.Consume(ctx, "api-1", func(_ gateway.CommandSent, r gateway.CommandResult, complete bool) {
			if complete {
				got <- r
			}
		})
	}()

	// Let the consumer resolve its starting position before anything is
	// written. It starts at the stream's current end, so a result written
	// first would be skipped — the same trade the command stream makes, and
	// the reason a result produced while its issuer was restarting is lost.
	time.Sleep(150 * time.Millisecond)

	sender.Complete(ctx, gateway.CommandResult{
		Device: "861234567890123", Result: jt808.ResultOK,
		Response:     &jt808.QueryAttributesResp{FirmwareVersion: "2.3.11"},
		AnswersMsgID: jt808.MsgQueryAttributes,
	})

	select {
	case r := <-got:
		// Without this the dispatcher's fallback correlation has nothing to
		// match on and the command times out despite being answered.
		if r.AnswersMsgID != jt808.MsgQueryAttributes {
			t.Errorf("AnswersMsgID = %s, want %s", r.AnswersMsgID, jt808.MsgQueryAttributes)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the outcome never arrived")
	}
}

func TestAnOutcomeWithNoIssuerIsDropped(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)

	// A locally dispatched command, or one from an instance that has since
	// gone. There is nobody to tell, and writing it anywhere would be a stream
	// nothing ever drains.
	results := redisstore.NewResults(client, redisstore.ResultOptions{})
	sender := results.NewSender(func(string, string) string { return "" })
	sender.Complete(t.Context(), gateway.CommandResult{CommandID: "orphan", Result: jt808.ResultOK})

	keys, err := client.Keys(t.Context(), redisstore.ResultPrefix+"*").Result()
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Errorf("wrote %v for a command nobody is waiting on", keys)
	}
}

func TestTheIssuerTravelsWithTheCommand(t *testing.T) {
	t.Parallel()
	_, client := newRedis(t)

	router := redisstore.NewRouter(client, redisstore.RouterOptions{}).Issuer("api-xyz")

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	got := make(chan string, 1)
	go func() {
		_ = router.Consume(ctx, "gw-1", func(d redisstore.Delivery) { got <- d.Issuer })
	}()
	time.Sleep(150 * time.Millisecond)

	if err := router.Route(ctx, "gw-1", &command.Command{
		ID: "cmd-1", Device: "861234567890123",
		MsgID: jt808.MsgQueryParams, Body: &jt808.QueryParams{},
		IssuedAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case issuer := <-got:
		// The gateway learns where to send the outcome from the command
		// itself. Nothing else tells it.
		if issuer != "api-xyz" {
			t.Errorf("issuer = %q, want api-xyz", issuer)
		}
	case <-ctx.Done():
		t.Fatal("the command never arrived")
	}
}
