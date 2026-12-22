package when

import (
	"fmt"
	"time"
)

// Format asks a model for a time. The offset makes it think of the zone.
const Format = "ISO 8601 in the owner's zone with its offset: 2026-12-25T15:00+03:00"

// Stamp tells a model what time it is for the owner.
func Stamp(now time.Time) string {
	return now.Format("Monday 2006-01-02 15:04 -07:00")
}

// ISO reads a time that a model wrote for the owner's zone. date is true for a
// day without an hour. A model that writes another offset than the owner's has
// usually forgotten to convert, so that is an error it can correct.
func ISO(text string, zone *time.Location) (at time.Time, date bool, err error) {
	if at, err = time.ParseInLocation(time.DateOnly, text, zone); err == nil {
		return at, true, nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04"} {
		if at, err = time.ParseInLocation(layout, text, zone); err == nil {
			return at, false, nil
		}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04Z07:00"} {
		if at, err = time.Parse(layout, text); err != nil {
			continue
		}
		_, given := at.Zone()
		at = at.In(zone)
		if _, owner := at.Zone(); given != owner {
			return at, false, fmt.Errorf("%q is not in the owner's zone, which is %s then", text, at.Format("-07:00"))
		}
		return at, false, nil
	}
	return time.Time{}, false, fmt.Errorf("%q is not an ISO 8601 time like 2026-12-25T15:00+03:00", text)
}
