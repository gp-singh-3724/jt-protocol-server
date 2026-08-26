package worker

import (
	"encoding/json"
	"fmt"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// alarmNames maps each alarm bit onto a low-cardinality label.
//
// The label set is fixed and small, which is what makes it safe as a metric
// dimension and useful as a ClickHouse LowCardinality column. See invariant 13.
var alarmNames = []struct {
	bit  uint32
	name string
}{
	{jt808.AlarmEmergency, "emergency"},
	{jt808.AlarmOverspeed, "overspeed"},
	{jt808.AlarmFatigue, "fatigue"},
	{jt808.AlarmDangerousDriving, "dangerous-driving"},
	{jt808.AlarmGNSSFault, "gnss-fault"},
	{jt808.AlarmGNSSAntennaCut, "gnss-antenna-cut"},
	{jt808.AlarmGNSSAntennaShort, "gnss-antenna-short"},
	{jt808.AlarmPowerUndervolt, "power-undervoltage"},
	{jt808.AlarmPowerCut, "power-cut"},
	{jt808.AlarmDisplayFault, "display-fault"},
	{jt808.AlarmTTSFault, "tts-fault"},
	{jt808.AlarmCameraFault, "camera-fault"},
	{jt808.AlarmDrivingTimeout, "driving-timeout"},
	{jt808.AlarmParkingTimeout, "parking-timeout"},
	{jt808.AlarmAreaCrossing, "area-crossing"},
	{jt808.AlarmRouteCrossing, "route-crossing"},
	{jt808.AlarmRouteTimeAbnorm, "route-time-abnormal"},
	{jt808.AlarmRouteDeviation, "route-deviation"},
	{jt808.AlarmVSSFault, "vss-fault"},
	{jt808.AlarmFuelAbnormal, "fuel-abnormal"},
	{jt808.AlarmVehicleStolen, "vehicle-stolen"},
	{jt808.AlarmIllegalIgnition, "illegal-ignition"},
	{jt808.AlarmIllegalMovement, "illegal-movement"},
	{jt808.AlarmCollision, "collision"},
	{jt808.AlarmRollover, "rollover"},
	{jt808.AlarmIllegalDoorOpen, "illegal-door-open"},
}

// AlarmKinds decomposes an alarm bitfield into names.
//
// A single report routinely raises several bits at once — a collision sets
// collision and often emergency — so this returns all of them rather than
// picking one, and the caller decides which leads.
func AlarmKinds(bits uint32) []string {
	if bits == 0 {
		return nil
	}
	out := make([]string, 0, 4)
	for _, a := range alarmNames {
		if bits&a.bit != 0 {
			out = append(out, a.name)
		}
	}
	if len(out) == 0 {
		// Bits this build does not recognise. Reporting the raw value beats
		// dropping the alarm: a newer firmware raising an unknown alarm is
		// still an alarm.
		out = append(out, fmt.Sprintf("unknown-0x%08x", bits))
	}
	return out
}

// Severe reports whether any bit warrants immediate attention rather than a
// daily digest.
func Severe(bits uint32) bool {
	const severe = jt808.AlarmEmergency | jt808.AlarmCollision | jt808.AlarmRollover |
		jt808.AlarmFatigue | jt808.AlarmVehicleStolen | jt808.AlarmIllegalMovement
	return bits&severe != 0
}

// unmarshalBody decodes a JSON-encoded message body into a typed value.
//
// Bodies travel as JSON on the backbone rather than as protocol bytes, so a
// consumer never has to parse JT/T 808. That is the boundary the whole event
// design rests on.
func unmarshalBody(raw json.RawMessage, into jt808.Body) error {
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("worker: decode %s body: %w", into.MsgID(), err)
	}
	return nil
}
