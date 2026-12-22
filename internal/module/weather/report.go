package weather

import (
	"fmt"
	"strings"
	"time"

	"github.com/veqri/veqri/internal/core"
	"github.com/veqri/veqri/internal/proto"
)

type report struct {
	Place     place     `json:"place"`
	FetchedAt time.Time `json:"fetchedAt"`
	Offset    int       `json:"offset"` // seconds east of UTC at the place
	Current   hour      `json:"current"`
	Feels     float64   `json:"feels"`
	Wind      float64   `json:"wind"`
	Hours     []hour    `json:"hours"`
	Days      []day     `json:"days"`
}

type hour struct {
	At     time.Time `json:"at"`
	Temp   float64   `json:"temp"`
	Code   int       `json:"code"`
	Chance int       `json:"chance"` // of rain or snow, percent
}

type day struct {
	At     time.Time `json:"at"`
	Min    float64   `json:"min"`
	Max    float64   `json:"max"`
	Code   int       `json:"code"`
	Chance int       `json:"chance"`
}

func (r *report) age() time.Duration { return time.Since(r.FetchedAt) }

func (r *report) zone() *time.Location { return time.FixedZone("", r.Offset) }

// at is the weather for a moment: as measured, or as forecast when the
// measurement has grown old.
func (r *report) at(now time.Time) hour {
	current := r.Current
	if now.Sub(r.FetchedAt) < time.Hour {
		return current
	}
	for _, h := range r.Hours {
		if h.At.After(now) {
			break
		}
		current = h
	}
	return current
}

type kind int

const (
	dry kind = iota
	rain
	snow
	storm
)

// kindOf sorts the WMO weather codes by what one does about them.
func kindOf(code int) kind {
	switch {
	case code >= 95:
		return storm
	case code >= 71 && code <= 77, code == 85, code == 86:
		return snow
	case code >= 51:
		return rain
	default:
		return dry
	}
}

// word names a WMO weather code.
func word(lang proto.Lang, code int) string {
	switch code {
	case 0:
		return core.Text(lang, "ясно", "clear")
	case 1:
		return core.Text(lang, "почти ясно", "mostly clear")
	case 2:
		return core.Text(lang, "облачно", "partly cloudy")
	case 3:
		return core.Text(lang, "пасмурно", "overcast")
	case 45, 48:
		return core.Text(lang, "туман", "fog")
	case 51, 53, 55:
		return core.Text(lang, "морось", "drizzle")
	case 56, 57, 66, 67:
		return core.Text(lang, "ледяной дождь", "freezing rain")
	case 61:
		return core.Text(lang, "небольшой дождь", "light rain")
	case 63:
		return core.Text(lang, "дождь", "rain")
	case 65:
		return core.Text(lang, "сильный дождь", "heavy rain")
	case 71:
		return core.Text(lang, "небольшой снег", "light snow")
	case 73, 85:
		return core.Text(lang, "снег", "snow")
	case 75, 86:
		return core.Text(lang, "сильный снег", "heavy snow")
	case 77:
		return core.Text(lang, "снежная крупа", "snow grains")
	case 80, 81:
		return core.Text(lang, "ливень", "showers")
	case 82:
		return core.Text(lang, "сильный ливень", "heavy showers")
	case 95:
		return core.Text(lang, "гроза", "thunderstorm")
	case 96, 99:
		return core.Text(lang, "гроза с градом", "thunderstorm with hail")
	}
	return core.Text(lang, "без осадков", "dry")
}

func (k kind) word(lang proto.Lang) string {
	switch k {
	case storm:
		return core.Text(lang, "гроза", "thunderstorm")
	case snow:
		return core.Text(lang, "снег", "snow")
	default:
		return core.Text(lang, "дождь", "rain")
	}
}

const ahead = 12 * time.Hour

// later says what changes in the coming hours: "дождь с 17", or "до 17" while
// it is raining. It is empty when nothing worth knowing changes.
func (r *report) later(lang proto.Lang, now time.Time) string {
	current := kindOf(r.at(now).Code)
	for i, h := range r.Hours {
		if !h.At.After(now) {
			continue
		}
		if h.At.Sub(now) > ahead {
			return ""
		}
		next := kindOf(h.Code)
		if next == current || next != dry && h.Chance < 30 {
			continue
		}
		at := h.At.In(r.zone()).Format("15")
		if next != dry {
			return next.word(lang) + core.Text(lang, " с ", " from ") + at
		}
		// One dry hour is a break, not the end.
		if i+1 < len(r.Hours) && kindOf(r.Hours[i+1].Code) != dry {
			continue
		}
		return core.Text(lang, "до ", "until ") + at
	}
	return ""
}

// describe is the weather as text: now, every third hour of a day, then days.
func (r *report) describe(lang proto.Lang, now time.Time) string {
	var b strings.Builder
	current := r.at(now)
	b.WriteString(degrees(current.Temp) + " " + word(lang, current.Code))
	if feels := round(r.Feels, 0); now.Sub(r.FetchedAt) < time.Hour && feels != round(current.Temp, 0) {
		b.WriteString(core.Text(lang, ", ощущается ", ", feels like ") + degrees(feels))
	}
	fmt.Fprintf(&b, core.Text(lang, "\nветер %.0f м/с", "\nwind %.0f m/s"), r.Wind)
	if later := r.later(lang, now); later != "" {
		b.WriteString(" · " + later)
	}
	b.WriteString("\n")
	for _, h := range r.Hours {
		if h.At.Before(now) || h.At.Sub(now) > 24*time.Hour || h.At.In(r.zone()).Hour()%3 != 0 {
			continue
		}
		b.WriteString("\n" + h.At.In(r.zone()).Format("15:04") + "  " + degrees(h.Temp) + " " + word(lang, h.Code))
		if h.Chance >= 20 && kindOf(h.Code) != dry {
			fmt.Fprintf(&b, " %d%%", h.Chance)
		}
	}
	b.WriteString("\n")
	today := now.In(r.zone()).Format(time.DateOnly)
	for _, d := range r.Days {
		at := d.At.In(r.zone())
		if at.Format(time.DateOnly) < today {
			continue
		}
		weekday := strings.Split(core.Text(lang, "вс пн вт ср чт пт сб", "Sun Mon Tue Wed Thu Fri Sat"), " ")[at.Weekday()]
		fmt.Fprintf(&b, "\n%s %d  %s…%s %s", weekday, at.Day(), degrees(d.Min), degrees(d.Max), word(lang, d.Code))
		if d.Chance >= 20 && kindOf(d.Code) != dry {
			fmt.Fprintf(&b, " %d%%", d.Chance)
		}
	}
	return b.String()
}

// degrees writes "−3°" with a real minus sign.
func degrees(temp float64) string {
	return strings.Replace(fmt.Sprintf("%.0f°", round(temp, 0)), "-", "−", 1)
}
