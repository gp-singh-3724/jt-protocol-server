package jt808

// Upgrade target types carried by [UpgradePackage] and [UpgradeResult].
const (
	UpgradeTerminal   uint8 = 0
	UpgradeICCardRead uint8 = 12
	UpgradeBeidou     uint8 = 52
)

// Upgrade outcomes reported by [UpgradeResult].
const (
	UpgradeSuccess   uint8 = 0
	UpgradeFailed    uint8 = 1
	UpgradeCancelled uint8 = 2
)

// Manufacturer identifier widths for 0x8108, which follow the same revision
// split as 0x0100.
const (
	upgradeManufacturerLen2013 = 5
	upgradeManufacturerLen2019 = 11
)

// UpgradePackage is message 0x8108, platform to terminal.
//
//	off  len  field
//	  0    1  upgrade type (see Upgrade* constants)
//	  1  5/11 manufacturer id (2013/2019)
//	       1  version string length
//	       n  version string, GBK
//	       4  package length
//	       n  package bytes
//
// Every requirement document mandates OTA upgrade, and this is the only message
// in the set whose body is megabytes rather than bytes. It is always
// sub-packaged, which makes it the one message where the reassembly budget in
// [Reassembler] is load-bearing rather than defensive.
//
// The platform must not retry this blindly. A terminal that has begun writing
// firmware and is interrupted may not come back, so dispatch treats it as
// at-most-once and waits for 0x0108 rather than for a general response.
type UpgradePackage struct {
	// Type selects what is being upgraded.
	Type uint8
	// Manufacturer must match the terminal's own, or it refuses the package.
	Manufacturer string
	// Version is the firmware version being installed.
	Version string
	// Package is the firmware image. It is copied on decode: the decoder never
	// retains the input slice.
	Package []byte
}

// MsgID implements [Body].
func (*UpgradePackage) MsgID() MsgID { return MsgUpgradePackage }

func upgradeManufacturerLen(v Version) int {
	if v == Version2019 {
		return upgradeManufacturerLen2019
	}
	return upgradeManufacturerLen2013
}

// DecodeBody implements [Body].
func (b *UpgradePackage) DecodeBody(c *Cursor, opts Options) error {
	b.Type = c.U8()
	b.Manufacturer = c.GBK(upgradeManufacturerLen(opts.Version))
	b.Version = c.GBK(int(c.U8()))

	n := c.U32()
	if c.Err() != nil {
		return c.Err()
	}
	// Never trust a length field: the cursor bounds-checks, and an oversized
	// declaration fails here rather than allocating what it asked for.
	if int64(n) > int64(c.Remaining()) {
		c.Failf("upgrade package length", n, "exceeds the bytes present")
		return c.Err()
	}
	b.Package = append([]byte(nil), c.Bytes(int(n))...)
	return c.Err()
}

// AppendBody implements [Body].
func (b *UpgradePackage) AppendBody(dst []byte, opts Options) ([]byte, error) {
	dst = AppendU8(dst, b.Type)

	var err error
	if dst, err = AppendGBKPadded(dst, b.Manufacturer, upgradeManufacturerLen(opts.Version)); err != nil {
		return dst, err
	}
	if dst, err = appendLenPrefixedGBK(dst, b.Version); err != nil {
		return dst, err
	}
	if len(b.Package) > 0xffffffff {
		return dst, &FieldError{Field: "package", Value: len(b.Package), Reason: "exceeds the 32-bit length field"}
	}
	//nolint:gosec // G115: bounds-checked immediately above
	dst = AppendU32(dst, uint32(len(b.Package)))
	return append(dst, b.Package...), nil
}

// UpgradeResult is message 0x0108, terminal to platform.
//
//	off  len  field
//	  0    1  upgrade type
//	  1    1  result (see Upgrade* outcome constants)
type UpgradeResult struct {
	// Type echoes what was upgraded.
	Type uint8
	// Result is the outcome.
	Result uint8
}

// MsgID implements [Body].
func (*UpgradeResult) MsgID() MsgID { return MsgUpgradeResult }

// DecodeBody implements [Body].
func (b *UpgradeResult) DecodeBody(c *Cursor, _ Options) error {
	b.Type = c.U8()
	b.Result = c.U8()
	return c.Err()
}

// AppendBody implements [Body].
func (b *UpgradeResult) AppendBody(dst []byte, _ Options) ([]byte, error) {
	return AppendU8(AppendU8(dst, b.Type), b.Result), nil
}
