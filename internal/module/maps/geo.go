package maps

import (
	"errors"
	"math"
	"sort"
)

const (
	earth  = 6371008.8 // mean radius, metres
	degree = math.Pi / 180
)

type point struct {
	Lat float64 `json:"lat"`
	Lon float64 `json:"lon"`
}

// from returns metres east and north of origin. The ground is taken as flat,
// which is right to a fraction of a percent within a city.
func (p point) from(origin point) (x, y float64) {
	lon := math.Mod(p.Lon-origin.Lon+540, 360) - 180
	return lon * degree * earth * math.Cos((p.Lat+origin.Lat)/2*degree), (p.Lat - origin.Lat) * degree * earth
}

func distance(a, b point) float64 {
	lat, lon := (b.Lat-a.Lat)*degree, (b.Lon-a.Lon)*degree
	h := math.Pow(math.Sin(lat/2), 2) + math.Cos(a.Lat*degree)*math.Cos(b.Lat*degree)*math.Pow(math.Sin(lon/2), 2)
	return 2 * earth * math.Asin(math.Sqrt(min(1, h)))
}

// bearing is the direction from a to b, clockwise from north, 0 to 360.
func bearing(a, b point) float64 {
	x, y := b.from(a)
	return math.Mod(math.Atan2(x, y)/degree+360, 360)
}

// line is a way over the ground. along holds the distance from the start to
// every point.
type line struct {
	points []point
	along  []float64
}

func newLine(points []point) line {
	var l line
	for _, p := range points {
		n := len(l.points)
		if n == 0 {
			l.points, l.along = append(l.points, p), append(l.along, 0)
		} else if step := distance(l.points[n-1], p); step > 0 {
			l.points, l.along = append(l.points, p), append(l.along, l.along[n-1]+step)
		}
	}
	return l
}

func (l line) length() float64 {
	if len(l.along) == 0 {
		return 0
	}
	return l.along[len(l.along)-1]
}

// at is the point that many metres from the start; before the start and after
// the end it is the end point.
func (l line) at(metres float64) point {
	i := sort.SearchFloat64s(l.along, metres)
	if i == 0 {
		return l.points[0]
	}
	if i == len(l.along) {
		return l.points[i-1]
	}
	a, b := l.points[i-1], l.points[i]
	part := (metres - l.along[i-1]) / (l.along[i] - l.along[i-1])
	return point{a.Lat + (b.Lat-a.Lat)*part, a.Lon + (b.Lon-a.Lon)*part}
}

// part cuts out the line between two distances.
func (l line) part(from, to float64) []point {
	from, to = max(from, 0), min(to, l.length())
	if from >= to {
		return nil
	}
	points := []point{l.at(from)}
	for i := sort.SearchFloat64s(l.along, from); i < len(l.along) && l.along[i] < to; i++ {
		if l.along[i] > from {
			points = append(points, l.points[i])
		}
	}
	return append(points, l.at(to))
}

// direction is where the line leads at a distance, seen over the next metres,
// so a small kink does not turn the picture.
func (l line) direction(metres, ahead float64) float64 {
	metres = min(metres, l.length()-ahead)
	return bearing(l.at(metres), l.at(metres+ahead))
}

// snap finds the place on the line nearest to p, looking only between two
// distances from the start. off is how far p is from it.
func (l line) snap(p point, from, to float64) (along, off float64) {
	along, off = 0, math.Inf(1)
	if len(l.points) == 1 {
		return 0, distance(p, l.points[0])
	}
	for i := 1; i < len(l.points); i++ {
		if l.along[i] < from || l.along[i-1] > to {
			continue
		}
		ax, ay := l.points[i-1].from(p)
		bx, by := l.points[i].from(p)
		part, d := nearest(0, 0, ax, ay, bx, by)
		if d < off {
			along, off = l.along[i-1]+(l.along[i]-l.along[i-1])*part, d
		}
	}
	return along, off
}

// nearest finds the point of the segment a–b closest to p: how far along the
// segment it is, 0 to 1, and its distance from p.
func nearest(px, py, ax, ay, bx, by float64) (part, d float64) {
	dx, dy := bx-ax, by-ay
	if square := dx*dx + dy*dy; square > 0 {
		part = min(1, max(0, ((px-ax)*dx+(py-ay)*dy)/square))
	}
	return part, math.Hypot(ax+dx*part-px, ay+dy*part-py)
}

// decode reads an encoded polyline with six decimals.
func decode(text string) ([]point, error) {
	var points []point
	var lat, lon int
	for i := 0; i < len(text); {
		for _, value := range []*int{&lat, &lon} {
			var bits, shift int
			for {
				if i == len(text) || shift > 30 {
					return nil, errors.New("broken polyline")
				}
				c := int(text[i]) - 63
				i++
				if c < 0 || c > 63 {
					return nil, errors.New("broken polyline")
				}
				bits |= (c & 31) << shift
				shift += 5
				if c < 32 {
					break
				}
			}
			if bits&1 == 1 {
				bits = ^bits
			}
			*value += bits >> 1
		}
		if lat < -90e6 || lat > 90e6 || lon < -180e6 || lon > 180e6 {
			return nil, errors.New("broken polyline")
		}
		points = append(points, point{float64(lat) / 1e6, float64(lon) / 1e6})
	}
	return points, nil
}
