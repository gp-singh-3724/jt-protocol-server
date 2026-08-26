package jt808

import "fmt"

// Body is a decoded message body. Every implementation lives in a file named
// body_<hex>_<name>.go so that an identifier seen in a hexdump maps to a file
// with one `ls | grep`.
type Body interface {
	// MsgID reports which message this body belongs to.
	MsgID() MsgID
	// DecodeBody reads the body from c. Implementations perform a flat
	// sequence of cursor reads and let the cursor's sticky error surface
	// truncation; they never panic and never retain c's input.
	DecodeBody(c *Cursor, opts Options) error
	// AppendBody appends the encoded body to dst.
	AppendBody(dst []byte, opts Options) ([]byte, error)
}

// bodies maps each implemented identifier to a constructor.
//
// This is a package-level table rather than a set of init() registrations so
// that the full set is visible in one place, greppable, and impossible to
// assemble in a surprising order. It is built once and never mutated, which is
// what makes concurrent reads safe without a mutex.
var bodies = newBodyRegistry()

func newBodyRegistry() map[MsgID]func() Body {
	return map[MsgID]func() Body{
		MsgTerminalGeneralResp: func() Body { return &TerminalGeneralResp{} },
		MsgPlatformGeneralResp: func() Body { return &PlatformGeneralResp{} },
		MsgHeartbeat:           func() Body { return &Heartbeat{} },
		MsgTerminalLogout:      func() Body { return &TerminalLogout{} },
		MsgTerminalRegister:    func() Body { return &TerminalRegister{} },
		MsgTerminalRegisterResp: func() Body {
			return &TerminalRegisterResp{}
		},
		MsgTerminalAuth:         func() Body { return &TerminalAuth{} },
		MsgRetransmitSubpackage: func() Body { return &RetransmitSubpackage{} },
		MsgLocationReport:       func() Body { return &LocationReport{} },
		MsgLocationQueryResp:    func() Body { return &LocationQueryResp{} },
		MsgLocationQuery:        func() Body { return &LocationQuery{} },
		MsgTrackingControl:      func() Body { return &TrackingControl{} },
		MsgBulkLocationUpload:   func() Body { return &BulkLocationUpload{} },
		MsgSetParams:            func() Body { return &SetParams{} },
		MsgQueryParams:          func() Body { return &QueryParams{} },
		MsgQueryParamsResp:      func() Body { return &QueryParamsResp{} },
		MsgTerminalControl:      func() Body { return &TerminalControl{} },
		MsgTextMessage:          func() Body { return &TextMessage{} },
		MsgMultimediaEvent:      func() Body { return &MultimediaEvent{} },
		MsgMultimediaUpload:     func() Body { return &MultimediaUpload{} },
		MsgMultimediaUploadResp: func() Body { return &MultimediaUploadResp{} },
		MsgCameraShot:           func() Body { return &CameraShot{} },
		MsgTransparentUp:        func() Body { return &TransparentUp{} },
		MsgTransparentDown:      func() Body { return &TransparentDown{} },

		// Time synchronisation. The platform is the clock; see invariant 10.
		MsgQueryServerTime:     func() Body { return &QueryServerTime{} },
		MsgQueryServerTimeResp: func() Body { return &QueryServerTimeResp{} },

		// Terminal attributes, parameters and over-the-air upgrade.
		MsgQueryAttributes:     func() Body { return &QueryAttributes{} },
		MsgQueryAttributesResp: func() Body { return &QueryAttributesResp{} },
		MsgQuerySpecificParams: func() Body { return &QuerySpecificParams{} },
		MsgUpgradePackage:      func() Body { return &UpgradePackage{} },
		MsgUpgradeResult:       func() Body { return &UpgradeResult{} },
		MsgAlarmConfirm:        func() Body { return &AlarmConfirm{} },
		MsgLinkDetection:       func() Body { return &LinkDetection{} },
		MsgQueryDriverIdentity: func() Body { return &QueryDriverIdentity{} },
		MsgDriverIdentity:      func() Body { return &DriverIdentity{} },

		// Stored multimedia retrieval.
		MsgCameraShotResp:       func() Body { return &CameraShotResp{} },
		MsgStoredMediaQuery:     func() Body { return &StoredMediaQuery{} },
		MsgStoredMediaQueryResp: func() Body { return &StoredMediaQueryResp{} },
		MsgStoredMediaUpload:    func() Body { return &StoredMediaUpload{} },
		MsgRecordStart:          func() Body { return &RecordStart{} },
		MsgSingleMediaUpload:    func() Body { return &SingleMediaUpload{} },

		// Geofencing. 0x0200 already reported area and route alarms; these are
		// what makes it possible to cause one.
		MsgSetCircularArea:       func() Body { return &SetCircularArea{} },
		MsgDeleteCircularArea:    func() Body { return &DeleteCircularArea{} },
		MsgSetRectangularArea:    func() Body { return &SetRectangularArea{} },
		MsgDeleteRectangularArea: func() Body { return &DeleteRectangularArea{} },
		MsgSetPolygonArea:        func() Body { return &SetPolygonArea{} },
		MsgDeletePolygonArea:     func() Body { return &DeletePolygonArea{} },
		MsgSetRoute:              func() Body { return &SetRoute{} },
		MsgDeleteRoute:           func() Body { return &DeleteRoute{} },
		MsgQueryAreaOrRoute:      func() Body { return &QueryAreaOrRoute{} },
		MsgQueryAreaOrRouteResp:  func() Body { return &QueryAreaOrRouteResp{} },

		// JT/T 1078 signalling. These are ordinary JT/T 808 messages; the
		// media stream they set up is a separate transport in pkg/jt1078.
		MsgAVAttributes:       func() Body { return &AVAttributes{} },
		MsgAVLiveRequest:      func() Body { return &AVLiveRequest{} },
		MsgAVLiveControl:      func() Body { return &AVLiveControl{} },
		MsgPlaybackRequest:    func() Body { return &PlaybackRequest{} },
		MsgPlaybackControl:    func() Body { return &PlaybackControl{} },
		MsgQueryResourceList:  func() Body { return &QueryResourceList{} },
		MsgAVResourceList:     func() Body { return &AVResourceList{} },
		MsgFileUploadRequest:  func() Body { return &FileUploadRequest{} },
		MsgFileUploadComplete: func() Body { return &FileUploadComplete{} },
		MsgQueryAVAttributes:  func() Body { return &QueryAVAttributes{} },
		MsgAVTransmissionStatus: func() Body {
			return &AVTransmissionStatus{}
		},
		MsgFileUploadControl: func() Body { return &FileUploadControl{} },

		// T/JSATL12 active safety. The bodies below carry opaque payloads
		// decoded by pkg/jtsatl, so this package does not depend on an
		// extension whose framing is still unconfirmed against hardware.
		MsgAttachmentUploadCommand: func() Body { return &AttachmentUploadCommand{} },
		MsgAttachmentInfo:          func() Body { return &AttachmentInfo{} },
		MsgAttachmentFileInfo:      func() Body { return &AttachmentFileInfo{} },
		MsgAttachmentFileComplete:  func() Body { return &AttachmentFileComplete{} },
	}
}

// Implemented reports whether a decoder exists for this identifier.
func Implemented(m MsgID) bool {
	_, ok := bodies[m]
	return ok
}

// ImplementedIDs returns every identifier with a decoder. Used by the fixture
// completeness test, which is what keeps "implemented but untested" from
// happening silently.
func ImplementedIDs() []MsgID {
	out := make([]MsgID, 0, len(bodies))
	for id := range bodies {
		out = append(out, id)
	}
	return out
}

// NewBody constructs an empty body for an identifier.
func NewBody(m MsgID) (Body, bool) {
	f, ok := bodies[m]
	if !ok {
		return nil, false
	}
	return f(), true
}

// Message is a decoded frame.
type Message struct {
	// Header is the decoded header.
	Header Header
	// Body is the decoded body, or nil when the identifier has no decoder or
	// the frame is one part of an incomplete sub-packaged message.
	Body Body
	// Raw holds the undecoded body bytes when Body is nil. It is a copy, so it
	// remains valid after the input buffer is reused.
	Raw []byte
}

// Decoded reports whether a typed body is present.
func (m Message) Decoded() bool { return m.Body != nil }

// Decode parses a complete unescaped payload — the output of [DecodeFrame] —
// into a header and, where a decoder exists, a typed body.
//
// An unrecognised identifier is not an error. Vendors invent message IDs
// freely, and a decoder that rejected them would drop legitimate traffic after
// a firmware rollout. Such a frame returns with Body nil and Raw populated;
// callers count it and move on.
//
// Sub-packaged frames also return with Body nil and Raw populated: a fragment
// cannot be decoded until the parts are reassembled. Feed those to a
// [Reassembler] and decode the result.
func Decode(payload []byte, opts Options) (Message, error) {
	h, body, err := DecodeHeader(payload, opts)
	if err != nil {
		return Message{}, err
	}

	msg := Message{Header: h}
	if h.Subpackage {
		msg.Raw = append([]byte(nil), body...)
		return msg, nil
	}

	factory, ok := bodies[h.MsgID]
	if !ok {
		msg.Raw = append([]byte(nil), body...)
		return msg, nil
	}

	// Several bodies have revision-dependent field widths, so the resolved
	// revision is passed down rather than the caller's possibly-Auto request.
	opts.Version = h.Version

	b := factory()
	c := NewCursor(body)
	if err := b.DecodeBody(c, opts); err != nil {
		return Message{}, fmt.Errorf("decode %s body: %w", h.MsgID, err)
	}
	if err := c.Err(); err != nil {
		return Message{}, fmt.Errorf("decode %s body: %w", h.MsgID, err)
	}
	msg.Body = b
	return msg, nil
}

// Encode appends a complete unescaped payload for h and b to dst. The caller
// wraps the result with [AppendFrame].
//
// The header's MsgID is taken from the body, so the two cannot disagree.
func Encode(dst []byte, h Header, b Body, opts Options) ([]byte, error) {
	body, err := b.AppendBody(nil, opts)
	if err != nil {
		return dst, fmt.Errorf("encode %s body: %w", b.MsgID(), err)
	}
	h.MsgID = b.MsgID()
	return AppendHeader(dst, h, body)
}

// EncodeFrame appends a complete on-the-wire frame, delimiters and checksum
// included. This is the convenience most callers want.
func EncodeFrame(dst []byte, h Header, b Body, opts Options) ([]byte, error) {
	payload, err := Encode(nil, h, b, opts)
	if err != nil {
		return dst, err
	}
	return AppendFrame(dst, payload), nil
}

// Result codes carried by the general response messages.
const (
	// ResultOK means the request succeeded.
	ResultOK uint8 = 0
	// ResultFailure means the request failed.
	ResultFailure uint8 = 1
	// ResultBadRequest means the message was malformed.
	ResultBadRequest uint8 = 2
	// ResultUnsupported means the receiver does not implement the message.
	ResultUnsupported uint8 = 3
	// ResultAlarmAcknowledged confirms an alarm was handled.
	ResultAlarmAcknowledged uint8 = 4
)
