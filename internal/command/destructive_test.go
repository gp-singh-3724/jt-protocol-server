package command_test

import (
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/command"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// Every command that loses data or interrupts service must be recognised, and
// every one that does not must not be — a confirmation prompt on a harmless
// query is how operators learn to click through them.
func TestDestructiveCommandsAreRecognised(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		body jt808.Body
		want bool
	}{
		{"factory reset", &jt808.TerminalControl{Command: jt808.ControlFactoryReset}, true},
		{"reboot", &jt808.TerminalControl{Command: jt808.ControlReset}, true},
		{"query upgrade state", &jt808.TerminalControl{Command: jt808.ControlQueryUpgrade}, false},

		// Uploading with deletion is the only copy of a clip leaving the card.
		{"media upload, deleting", &jt808.StoredMediaUpload{Delete: jt808.MediaDelete}, true},
		{"media upload, keeping", &jt808.StoredMediaUpload{Delete: jt808.MediaKeep}, false},
		{"single upload, deleting", &jt808.SingleMediaUpload{Delete: jt808.MediaDelete}, true},
		{"single upload, keeping", &jt808.SingleMediaUpload{Delete: jt808.MediaKeep}, false},

		// An empty identifier list means "delete every one of these", and the
		// platform has no copy of what it removed.
		{"delete all circular areas", &jt808.DeleteCircularArea{}, true},
		{"delete one circular area", &jt808.DeleteCircularArea{IDs: []uint32{1}}, false},
		{"delete all routes", &jt808.DeleteRoute{}, true},
		{"replace every area", &jt808.SetCircularArea{Policy: jt808.AreaReplaceAll}, true},
		{"append an area", &jt808.SetCircularArea{Policy: jt808.AreaAppend}, false},

		// A wrong server address strands a device permanently, with only the
		// out-of-band SMS path left to recover it.
		{
			"set server address",
			&jt808.SetParams{Params: []jt808.Param{{ID: jt808.ParamMainServerAddr}}},
			true,
		},
		{
			"set heartbeat",
			&jt808.SetParams{Params: []jt808.Param{{ID: jt808.ParamHeartbeatInterval}}},
			false,
		},

		{"query location", &jt808.LocationQuery{}, false},
		{"query attributes", &jt808.QueryAttributes{}, false},
		{"link check", &jt808.LinkDetection{}, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := command.IsDestructive(tc.body); got != tc.want {
				t.Errorf("IsDestructive(%T) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}
