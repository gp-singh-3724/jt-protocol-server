package httpapi

import (
	"errors"
	"net/http"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// ArgSpec describes one argument a command accepts.
type ArgSpec struct {
	Name string `json:"name"`
	// Type is "number", "text", "bool" or "time", which is what a form needs
	// to render an input for it.
	Type string `json:"type"`
	// Default is what the command uses when the argument is omitted. A
	// required argument has no default.
	Default any `json:"default,omitempty"`
	// Required marks an argument the command cannot be built without.
	Required bool `json:"required,omitempty"`
	// Help is one line, shown next to the field.
	Help string `json:"help,omitempty"`
}

// CommandSpec is one command the platform will issue.
type CommandSpec struct {
	ID    string    `json:"id"`
	Label string    `json:"label"`
	Group string    `json:"group"`
	Args  []ArgSpec `json:"args,omitempty"`
	// Destructive is a hint for the interface, so a form can warn before the
	// request is made. It is not the authority: command.IsDestructive decides
	// at issue time, from the built message.
	Destructive bool `json:"destructive,omitempty"`
	// NeedsStorage marks a command whose body cannot be built from the request
	// alone, so a dry run has to reach for it.
	NeedsStorage bool `json:"needs_storage,omitempty"`

	// build turns arguments into a message. Nil for commands built elsewhere
	// because they need I/O.
	build func(args map[string]any) (jt808.Body, error)
}

// commandCatalogue is every command this surface will issue.
//
// One table rather than a switch and a separate list for the console, because
// two lists of the same thing drift: the console had twelve commands when the
// API had thirty-two, and nothing could have noticed. Anything reading the
// catalogue is reading what will actually be built.
//
// The set is explicit rather than reflective. A "send any message with these
// bytes" endpoint would be easier to write and would hand anyone reaching this
// surface the ability to reflash a fleet.
var commandCatalogue = []CommandSpec{
	// --- position ---
	{
		ID: "query-location", Label: "Query position", Group: "Position",
		build: func(map[string]any) (jt808.Body, error) { return &jt808.LocationQuery{}, nil },
	},
	{
		ID: "tracking", Label: "Temporary tracking", Group: "Position",
		Args: []ArgSpec{
			{Name: "interval_sec", Type: "number", Default: 10, Help: "reporting cadence while tracking"},
			{Name: "duration_sec", Type: "number", Default: 600, Help: "how long tracking lasts"},
		},
		build: func(args map[string]any) (jt808.Body, error) {
			interval, err := uint16Arg(args, "interval_sec", 10)
			if err != nil {
				return nil, err
			}
			duration, err := uint32Arg(args, "duration_sec", 600)
			if err != nil {
				return nil, err
			}
			return &jt808.TrackingControl{IntervalSec: interval, DurationSec: duration}, nil
		},
	},

	// --- what the device is ---
	{
		ID: "query-attributes", Label: "Request device info", Group: "Device",
		build: func(map[string]any) (jt808.Body, error) { return &jt808.QueryAttributes{}, nil },
	},
	{
		ID: "query-params", Label: "Query all parameters", Group: "Device",
		build: func(map[string]any) (jt808.Body, error) { return &jt808.QueryParams{}, nil },
	},
	{
		ID: "query-param", Label: "Query named parameters", Group: "Device",
		Args: []ArgSpec{{Name: "ids", Type: "text", Required: true, Help: "parameter identifiers, comma-separated"}},
		build: func(args map[string]any) (jt808.Body, error) {
			ids, err := uint32ListArg(args, "ids")
			if err != nil {
				return nil, err
			}
			if len(ids) == 0 {
				return nil, errNoParameterIDs
			}
			return &jt808.QuerySpecificParams{IDs: ids}, nil
		},
	},
	{
		ID: "query-driver", Label: "Who is driving", Group: "Device",
		build: func(map[string]any) (jt808.Body, error) { return &jt808.QueryDriverIdentity{}, nil },
	},
	{
		ID: "query-av-attributes", Label: "Query camera capabilities", Group: "Device",
		build: func(map[string]any) (jt808.Body, error) { return &jt808.QueryAVAttributes{}, nil },
	},
	{
		ID: "link-check", Label: "Check the link is alive", Group: "Device",
		build: func(map[string]any) (jt808.Body, error) { return &jt808.LinkDetection{}, nil },
	},
	{
		ID: "set-heartbeat", Label: "Set heartbeat interval", Group: "Device",
		Args: []ArgSpec{{Name: "seconds", Type: "number", Default: 30}},
		build: func(args map[string]any) (jt808.Body, error) {
			seconds, err := uint32Arg(args, "seconds", 30)
			if err != nil {
				return nil, err
			}
			return &jt808.SetParams{Params: []jt808.Param{
				{ID: jt808.ParamHeartbeatInterval, Value: be32Bytes(seconds)},
			}}, nil
		},
	},
	{
		ID: "text", Label: "Send text to the driver", Group: "Device",
		Args: []ArgSpec{{Name: "text", Type: "text", Required: true}},
		build: func(args map[string]any) (jt808.Body, error) {
			text, err := stringArg(args, "text")
			if err != nil {
				return nil, err
			}
			return &jt808.TextMessage{
				Flags: jt808.TextFlagDisplay | jt808.TextFlagTTS, Type: 1, Text: text,
			}, nil
		},
	},

	// --- alarms ---
	{
		ID: "confirm-alarm", Label: "Confirm an alarm", Group: "Alarms",
		Args: []ArgSpec{
			{Name: "types", Type: "number", Default: int(jt808.ConfirmEmergency), Help: "alarm bitfield to clear"},
			{Name: "alarm_serial", Type: "number", Default: 0, Help: "0 confirms every alarm of these types"},
		},
		build: func(args map[string]any) (jt808.Body, error) {
			types, err := uint32Arg(args, "types", jt808.ConfirmEmergency)
			if err != nil {
				return nil, err
			}
			serial, err := uint16Arg(args, "alarm_serial", 0)
			if err != nil {
				return nil, err
			}
			return &jt808.AlarmConfirm{AckSerial: serial, Types: types}, nil
		},
	},

	// --- media ---
	{
		ID: "snapshot", Label: "Take a snapshot", Group: "Media",
		Args: []ArgSpec{{Name: "channel", Type: "number", Default: 1}},
		build: func(args map[string]any) (jt808.Body, error) {
			channel, err := uint8Arg(args, "channel", 1)
			if err != nil {
				return nil, err
			}
			return &jt808.CameraShot{Channel: channel, Count: 1, Resolution: 3, Quality: 6}, nil
		},
	},
	{
		ID: "media-index", Label: "List stored media", Group: "Media",
		Args:  mediaSelectionArgs(),
		build: func(args map[string]any) (jt808.Body, error) { return buildMediaSelection(args) },
	},
	{
		ID: "media-upload", Label: "Upload one media item", Group: "Media",
		Args: []ArgSpec{
			{Name: "media_id", Type: "number", Required: true},
			{Name: "delete", Type: "bool", Default: false, Help: "remove it from the card once uploaded"},
		},
		build: func(args map[string]any) (jt808.Body, error) {
			id, err := uint32Arg(args, "media_id", 0)
			if err != nil {
				return nil, err
			}
			if id == 0 {
				return nil, errNoMediaID
			}
			return &jt808.SingleMediaUpload{MediaID: id, Delete: deleteFlag(args)}, nil
		},
	},
	{
		ID: "media-upload-range", Label: "Upload media in a window", Group: "Media",
		Args: append(mediaSelectionArgs(),
			ArgSpec{Name: "delete", Type: "bool", Default: false, Help: "remove from the card once uploaded"}),
		build: func(args map[string]any) (jt808.Body, error) {
			sel, err := buildMediaSelection(args)
			if err != nil {
				return nil, err
			}
			return &jt808.StoredMediaUpload{Selection: *sel, Delete: deleteFlag(args)}, nil
		},
	},
	{
		ID: "record-audio", Label: "Record audio", Group: "Media",
		Args: []ArgSpec{{Name: "duration_sec", Type: "number", Default: 60}},
		build: func(args map[string]any) (jt808.Body, error) {
			duration, err := uint16Arg(args, "duration_sec", 60)
			if err != nil {
				return nil, err
			}
			return &jt808.RecordStart{
				Command: jt808.RecordBegin, DurationSec: duration,
				Disposition: jt808.RecordSaveToCard, SampleRate: jt808.SampleRate8k,
			}, nil
		},
	},
	{
		ID: "stop-record-audio", Label: "Stop recording audio", Group: "Media",
		build: func(map[string]any) (jt808.Body, error) {
			return &jt808.RecordStart{Command: jt808.RecordStop}, nil
		},
	},

	// --- video ---
	{
		ID: "live-view", Label: "Start live view", Group: "Video",
		Args: []ArgSpec{
			{Name: "channel", Type: "number", Default: 1},
			{Name: "relay_address", Type: "text", Required: true, Help: "where the terminal sends the stream"},
			{Name: "relay_port", Type: "number", Default: 7800},
			{Name: "main_stream", Type: "bool", Default: false, Help: "roughly four times the bandwidth"},
		},
		build: buildLiveView,
	},
	{
		ID: "stop-live-view", Label: "Stop live view", Group: "Video",
		Args: []ArgSpec{{Name: "channel", Type: "number", Default: 1}},
		build: func(args map[string]any) (jt808.Body, error) {
			channel, err := uint8Arg(args, "channel", 1)
			if err != nil {
				return nil, err
			}
			return &jt808.AVLiveControl{
				Channel: channel, Control: jt808.LiveClose, CloseWhat: jt808.CloseAudioVideo,
			}, nil
		},
	},
	{
		ID: "list-recordings", Label: "List recordings", Group: "Video",
		Args: []ArgSpec{
			{Name: "channel", Type: "number", Default: 0, Help: "0 lists every channel"},
			{Name: "from", Type: "time", Help: "defaults to an hour ago"},
			{Name: "to", Type: "time", Help: "defaults to now"},
		},
		build: buildResourceQuery,
	},
	{
		ID: "playback", Label: "Play back a recording", Group: "Video",
		Args: []ArgSpec{
			{Name: "channel", Type: "number", Default: 1},
			{Name: "relay_address", Type: "text", Required: true},
			{Name: "relay_port", Type: "number", Default: 7800},
			{Name: "from", Type: "time"},
			{Name: "to", Type: "time"},
			{Name: "speed", Type: "number", Default: 0, Help: "0 is real time"},
			{Name: "main_stream", Type: "bool", Default: false},
		},
		build: buildPlayback,
	},
	{
		ID: "stop-playback", Label: "Stop playback", Group: "Video",
		Args: []ArgSpec{{Name: "channel", Type: "number", Default: 1}},
		build: func(args map[string]any) (jt808.Body, error) {
			channel, err := uint8Arg(args, "channel", 1)
			if err != nil {
				return nil, err
			}
			return &jt808.PlaybackControl{Channel: channel, Control: jt808.PlaybackStop}, nil
		},
	},

	// --- geofencing ---
	{
		ID: "set-geofence", Label: "Add a circular geofence", Group: "Geofencing",
		Args: []ArgSpec{
			{Name: "id", Type: "number", Required: true, Help: "the terminal's identifier for this area"},
			{Name: "latitude", Type: "number", Required: true},
			{Name: "longitude", Type: "number", Required: true},
			{Name: "radius_m", Type: "number", Default: 200},
			{Name: "name", Type: "text", Help: "shown on the terminal"},
			{Name: "speed_limit_kph", Type: "number", Default: 0, Help: "0 sets no limit"},
		},
		build: buildCircularGeofence,
	},
	{
		ID: "delete-geofence", Label: "Delete geofences", Group: "Geofencing",
		Args: []ArgSpec{{
			Name: "ids", Type: "text",
			Help: "identifiers, comma-separated; empty deletes every circular area",
		}},
		Destructive: true,
		build: func(args map[string]any) (jt808.Body, error) {
			ids, err := uint32ListArg(args, "ids")
			if err != nil {
				return nil, err
			}
			return &jt808.DeleteCircularArea{IDs: ids}, nil
		},
	},
	{
		ID: "query-geofences", Label: "Read back geofences", Group: "Geofencing",
		build: func(map[string]any) (jt808.Body, error) {
			return &jt808.QueryAreaOrRoute{Shape: jt808.ShapeCircular}, nil
		},
	},

	// --- maintenance ---
	{
		ID: "upgrade", Label: "Upgrade firmware", Group: "Maintenance",
		Args: []ArgSpec{
			{Name: "firmware_id", Type: "text", Required: true, Help: "digest from POST /api/v1/firmware"},
			{Name: "version", Type: "text", Help: "overrides the stored version"},
			{Name: "manufacturer", Type: "text", Help: "overrides the stored manufacturer"},
		},
		Destructive:  true,
		NeedsStorage: true,
		// Built by Server.buildUpgrade: the image comes from storage, so this
		// one cannot be a pure function of the request.
	},
	{
		ID: "reboot", Label: "Reboot the device", Group: "Maintenance", Destructive: true,
		build: func(map[string]any) (jt808.Body, error) {
			return &jt808.TerminalControl{Command: jt808.ControlReset}, nil
		},
	},
	{
		ID: "shutdown", Label: "Shut the device down", Group: "Maintenance", Destructive: true,
		build: func(map[string]any) (jt808.Body, error) {
			return &jt808.TerminalControl{Command: jt808.ControlShutdown}, nil
		},
	},
	{
		ID: "factory-reset", Label: "Factory reset", Group: "Maintenance", Destructive: true,
		build: func(map[string]any) (jt808.Body, error) {
			return &jt808.TerminalControl{Command: jt808.ControlFactoryReset}, nil
		},
	},
	{
		ID: "set-server", Label: "Change the server address", Group: "Maintenance", Destructive: true,
		Args: []ArgSpec{{Name: "address", Type: "text", Required: true}},
		build: func(args map[string]any) (jt808.Body, error) {
			addr, err := stringArg(args, "address")
			if err != nil {
				return nil, err
			}
			// A wrong address strands the device permanently, with only the
			// out-of-band SMS path left to recover it.
			return &jt808.SetParams{Params: []jt808.Param{
				{ID: jt808.ParamMainServerAddr, Value: []byte(addr)},
			}}, nil
		},
	},
}

// mediaSelectionArgs are the fields 0x8802 and 0x8803 share.
func mediaSelectionArgs() []ArgSpec {
	return []ArgSpec{
		{Name: "kind", Type: "number", Default: int(jt808.MediaKindVideo), Help: "0 image, 1 audio, 2 video"},
		{Name: "channel", Type: "number", Default: 0, Help: "0 is every channel"},
		{Name: "event", Type: "number", Default: int(jt808.MediaEventAll), Help: "255 is any event"},
		{Name: "from", Type: "time", Help: "defaults to an hour ago"},
		{Name: "to", Type: "time", Help: "defaults to now"},
	}
}

// commandByID indexes the catalogue. Built once at start, never mutated, so
// concurrent reads need no lock.
var commandByID = func() map[string]CommandSpec {
	out := make(map[string]CommandSpec, len(commandCatalogue))
	for _, spec := range commandCatalogue {
		out[spec.ID] = spec
	}
	return out
}()

// Catalogue returns every command this surface will issue.
func Catalogue() []CommandSpec { return commandCatalogue }

// handleCommandCatalogue serves the command vocabulary, so an interface renders
// what the platform will actually accept rather than its own idea of it.
func (s *Server) handleCommandCatalogue(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"commands": commandCatalogue,
		"count":    len(commandCatalogue),
	})
}

// errNoParameterIDs and errNoMediaID are the two cases where an argument's
// absence is not something a default can paper over.
var (
	errNoParameterIDs = errors.New("query-param needs at least one parameter id")
	errNoMediaID      = errors.New("media-upload needs a media_id")
)
