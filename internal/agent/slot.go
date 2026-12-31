package agent

import (
	"fmt"
	"time"
)

// DefaultUploadIntervalHours is the default upload slot interval.
const DefaultUploadIntervalHours = 3

// LatestDueSlot returns the latest 3-hour slot (00:00, 03:00, ..., 21:00)
// that is due at now in loc, and the slot's start time in loc.
func LatestDueSlot(now time.Time, loc *time.Location) (string, time.Time, error) {
	return LatestDueSlotWithInterval(now, loc, DefaultUploadIntervalHours)
}

// LatestDueSlotWithInterval returns the latest due slot for an interval in
// hours that divides 24 evenly, and the slot's start time in loc.
func LatestDueSlotWithInterval(now time.Time, loc *time.Location, intervalHours int) (string, time.Time, error) {
	if loc == nil {
		return "", time.Time{}, fmt.Errorf("timezone location is nil")
	}
	if intervalHours < 1 || intervalHours > 24 || 24%intervalHours != 0 {
		return "", time.Time{}, fmt.Errorf("upload interval must be a divisor of 24 between 1 and 24, got %d", intervalHours)
	}
	local := now.In(loc)
	y, m, d := local.Date()
	hour := (local.Hour() / intervalHours) * intervalHours
	slotTime := time.Date(y, m, d, hour, 0, 0, 0, loc)
	return slotTime.Format("20060102T1504"), slotTime, nil
}
