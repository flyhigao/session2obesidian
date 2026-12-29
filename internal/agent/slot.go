package agent

import (
	"fmt"
	"time"
)

// LatestDueSlot returns the latest 00:00 or 12:00 slot that is due at now in
// loc, and the slot's start time in loc.
func LatestDueSlot(now time.Time, loc *time.Location) (string, time.Time, error) {
	if loc == nil {
		return "", time.Time{}, fmt.Errorf("timezone location is nil")
	}
	local := now.In(loc)
	y, m, d := local.Date()
	slotTime := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if local.Hour() >= 12 {
		slotTime = time.Date(y, m, d, 12, 0, 0, 0, loc)
	}
	return slotTime.Format("20060102T1504"), slotTime, nil
}
