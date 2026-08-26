package jt808

// Common terminal parameter identifiers. The full table is large and heavily
// vendor-extended above 0xF000; see docs/02-protocol/jt808/parameters-8103.md.
const (
	ParamHeartbeatInterval uint32 = 0x0001
	ParamTCPTimeout        uint32 = 0x0002
	ParamTCPRetries        uint32 = 0x0003
	ParamMainServerAPN     uint32 = 0x0010
	ParamMainServerAddr    uint32 = 0x0013
	ParamBackupServerAddr  uint32 = 0x0017
	ParamTCPPort           uint32 = 0x0018
	ParamReportStrategy    uint32 = 0x0020
	ParamReportScheme      uint32 = 0x0021
	ParamSleepInterval     uint32 = 0x0027
	ParamDefaultInterval   uint32 = 0x0029
	ParamSpeedLimit        uint32 = 0x0055
	ParamOverspeedDuration uint32 = 0x0056
	// ParamAVChannelConfig and its neighbours are the JT/T 1078 additions.
	ParamAVChannelConfig uint32 = 0x0075
	ParamAVFormatConfig  uint32 = 0x0076
	ParamAVAlarmConfig   uint32 = 0x0077
)

// Param is one terminal parameter as it appears on the wire.
//
// The value stays as bytes because the width is determined by the identifier,
// and the identifier space is open: a vendor extension we have never seen must
// round-trip intact rather than being rejected or truncated.
type Param struct {
	// ID is the parameter identifier.
	ID uint32
	// Value is a copy of the parameter's payload.
	Value []byte
}

// Uint32 interprets the value as a big-endian uint32.
func (p Param) Uint32() (uint32, bool) {
	if len(p.Value) != 4 {
		return 0, false
	}
	return be32(p.Value), true
}

// Text interprets the value as GBK text.
func (p Param) Text() (string, error) { return decodeGBK(p.Value) }

// SetParams is message 0x8103, platform to terminal.
//
//	off  len  field
//	  0    1  parameter count
//	  1    n  repeated: id (4 bytes), length (1 byte), value
type SetParams struct {
	// Params are the parameters to apply.
	Params []Param
}

// MsgID implements [Body].
func (*SetParams) MsgID() MsgID { return MsgSetParams }

// DecodeBody implements [Body].
func (b *SetParams) DecodeBody(c *Cursor, _ Options) error {
	b.Params = decodeParams(c)
	return c.Err()
}

// AppendBody implements [Body].
func (b *SetParams) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return appendParams(dst, b.Params)
}

func decodeParams(c *Cursor) []Param {
	count := int(c.U8())
	if c.Err() != nil {
		return nil
	}
	// Size against what the body can hold, not against the declared count: the
	// smallest encoded parameter is 4 id bytes plus a length byte.
	const minParamLen = 5
	out := make([]Param, 0, min(count, c.Remaining()/minParamLen+1))
	for range count {
		id := c.U32()
		n := int(c.U8())
		v := c.Bytes(n)
		if c.Err() != nil {
			return out
		}
		out = append(out, Param{ID: id, Value: v})
	}
	return out
}

func appendParams(dst []byte, params []Param) ([]byte, error) {
	if len(params) > 255 {
		return dst, &FieldError{Field: "params", Value: len(params), Reason: "exceeds the 255-entry count field"}
	}
	//nolint:gosec // G115: len(params) bounds-checked against 255 immediately above
	dst = AppendU8(dst, byte(len(params)))
	for _, p := range params {
		if len(p.Value) > 255 {
			return dst, &FieldError{Field: "param", Value: p.ID, Reason: "value exceeds the 255-byte length field"}
		}
		dst = AppendU32(dst, p.ID)
		//nolint:gosec // G115: len(p.Value) bounds-checked against 255 immediately above
		dst = AppendU8(dst, byte(len(p.Value)))
		dst = append(dst, p.Value...)
	}
	return dst, nil
}
