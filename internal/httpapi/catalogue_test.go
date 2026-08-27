package httpapi_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/internal/httpapi"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// defaultArgs fills in every argument that has a default, which is what a form
// would submit if the operator changed nothing.
func defaultArgs(spec httpapi.CommandSpec) map[string]any {
	args := map[string]any{}
	for _, a := range spec.Args {
		if a.Default != nil {
			args[a.Name] = a.Default
		}
	}
	return args
}

func TestEveryCatalogueEntryBuildsFromItsOwnDefaults(t *testing.T) {
	t.Parallel()

	// The catalogue is what an interface renders a form from. An entry that
	// cannot be built is a form that always fails on submit, and the only way
	// to find that out otherwise is for someone to try it.
	for _, spec := range httpapi.Catalogue() {
		t.Run(spec.ID, func(t *testing.T) {
			t.Parallel()

			args := defaultArgs(spec)
			required := false
			for _, a := range spec.Args {
				if a.Required {
					required = true
				}
			}

			body, err := httpapi.BuildForTest(spec.ID, args)
			switch {
			case spec.NeedsStorage:
				// Built by the server from storage; nothing to check here
				// beyond the catalogue not claiming it is pure.
				return
			case required:
				// A command with a required argument must refuse to build
				// without it, rather than inventing a value.
				if err == nil {
					t.Errorf("built without its required arguments: %v", body)
				}
				return
			case err != nil:
				t.Fatalf("build with defaults failed: %v", err)
			case body == nil:
				t.Fatal("built a nil message")
			}
		})
	}
}

func TestCatalogueDestructiveHintsMatchTheAuthority(t *testing.T) {
	t.Parallel()

	// The hint lets a form warn before the request is made; IsDestructive
	// decides at issue time. If they disagree, an operator is either warned
	// about something harmless — which teaches them to click through — or not
	// warned about something that is not.
	for _, spec := range httpapi.Catalogue() {
		if spec.NeedsStorage {
			continue
		}
		hasRequired := false
		for _, a := range spec.Args {
			if a.Required {
				hasRequired = true
			}
		}
		if hasRequired {
			continue // cannot be built without operator input
		}

		body, err := httpapi.BuildForTest(spec.ID, defaultArgs(spec))
		if err != nil {
			t.Fatalf("%s: %v", spec.ID, err)
		}
		if got := command.IsDestructive(body); got != spec.Destructive {
			t.Errorf("%s: catalogue says destructive=%v, IsDestructive says %v",
				spec.ID, spec.Destructive, got)
		}
	}
}

func TestCatalogueIdentifiersAreUnique(t *testing.T) {
	t.Parallel()

	seen := map[string]bool{}
	for _, spec := range httpapi.Catalogue() {
		if seen[spec.ID] {
			t.Errorf("duplicate command id %q; the later one is unreachable", spec.ID)
		}
		seen[spec.ID] = true
		if spec.Label == "" || spec.Group == "" {
			t.Errorf("%s has no label or group, so nothing can render it", spec.ID)
		}
	}
}

func TestCatalogueIsServed(t *testing.T) {
	t.Parallel()

	srv := httpapi.New(httpapi.Config{}, httpapi.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/commands", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d, want 200", rec.Code)
	}
	var got struct {
		Count    int                   `json:"count"`
		Commands []httpapi.CommandSpec `json:"commands"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Count != len(httpapi.Catalogue()) {
		t.Errorf("served %d commands, catalogue has %d", got.Count, len(httpapi.Catalogue()))
	}
	// The catalogue is served without a dispatcher configured, deliberately:
	// an interface needs to render its forms before anything is connected.
	if len(got.Commands) == 0 {
		t.Error("served an empty catalogue")
	}
}

func TestACompletedQueryReturnsItsAnswer(t *testing.T) {
	t.Parallel()

	// The payload travels back from the gateway through the dispatcher. If the
	// handler drops it, every part of that path is machinery serving nobody.
	answer := &jt808.QueryParamsResp{
		AckSerial: 7,
		Params:    []jt808.Param{{ID: jt808.ParamHeartbeatInterval, Value: []byte{0, 0, 0, 30}}},
	}
	srv := httpapi.New(httpapi.Config{}, httpapi.Options{
		Commands: &fakeCommands{answer: answer},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	body := strings.NewReader(`{"type":"query-params","wait":true}`)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/devices/861234567890123/commands", body)
	req.Header.Set("content-type", "application/json")
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("code = %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		OK     bool `json:"ok"`
		Answer *struct {
			MsgID string `json:"msg_id"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Answer == nil {
		t.Fatalf("no answer in the response: %s", rec.Body)
	}
	if !strings.Contains(got.Answer.MsgID, "0x0104") {
		t.Errorf("answer msg_id = %q, want the 0x0104 reply", got.Answer.MsgID)
	}
	if !strings.Contains(rec.Body.String(), "Params") {
		t.Errorf("the answer carried no parameters: %s", rec.Body)
	}
}
