package maps

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

const (
	pictureWidth  = 288
	pictureHeight = 144
	// The owner is below the middle, so there is more to see ahead.
	ownerX = 144
	ownerY = 112
)

// canvas holds brightness from 0 to 15, the greys of the display.
type canvas [pictureWidth * pictureHeight]float64

// cover paints where cover is 1, leaves alone where it is 0, and mixes at the edge.
type cover [pictureWidth * pictureHeight]float64

func (c *canvas) paint(shape *cover, grey float64) {
	for i, part := range shape {
		c[i] += (grey - c[i]) * part
	}
}

type dot struct{ x, y float64 }

// stroke covers a line with round ends and joints.
func stroke(points []dot, width float64) *cover {
	var shape cover
	r := width / 2
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		for y := clamp(math.Min(a.y, b.y)-r-1, pictureHeight); y < clamp(math.Max(a.y, b.y)+r+2, pictureHeight); y++ {
			for x := clamp(math.Min(a.x, b.x)-r-1, pictureWidth); x < clamp(math.Max(a.x, b.x)+r+2, pictureWidth); x++ {
				_, d := nearest(float64(x)+0.5, float64(y)+0.5, a.x, a.y, b.x, b.y)
				i := y*pictureWidth + x
				shape[i] = max(shape[i], min(1, r+0.5-d))
			}
		}
	}
	for i := range shape {
		shape[i] = max(0, shape[i])
	}
	return &shape
}

// fill covers a polygon and grows it by some pixels.
func fill(points []dot, grow float64) *cover {
	var shape cover
	for y := range pictureHeight {
		for x := range pictureWidth {
			px, py := float64(x)+0.5, float64(y)+0.5
			edge, inside := math.Inf(1), false
			for i, a := range points {
				b := points[(i+1)%len(points)]
				_, d := nearest(px, py, a.x, a.y, b.x, b.y)
				edge = min(edge, d)
				if (a.y > py) != (b.y > py) && px < (b.x-a.x)*(py-a.y)/(b.y-a.y)+a.x {
					inside = !inside
				}
			}
			if inside {
				edge = -edge
			}
			shape[y*pictureWidth+x] = min(1, max(0, grow+0.5-edge))
		}
	}
	return &shape
}

func clamp(v float64, size int) int { return max(0, min(size, int(math.Floor(v)))) }

func (c *canvas) png() []byte {
	palette := make(color.Palette, 16)
	for i := range palette {
		palette[i] = color.Gray{Y: uint8(i * 17)}
	}
	picture := image.NewPaletted(image.Rect(0, 0, pictureWidth, pictureHeight), palette)
	for i, grey := range c {
		picture.Pix[i] = uint8(math.Round(min(15, max(0, grey))))
	}
	var out bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestCompression}
	_ = encoder.Encode(&out, picture) // a buffer takes everything
	return out.Bytes()
}

// picture shows the route turned to the direction of travel: what lies ahead is
// up, the way already gone is dim, the next manoeuvre is an arrow.
func (g *guide) picture() []byte {
	way := g.route.line
	middle := way.at(g.along)
	if g.off > 0 {
		middle = g.at
	}
	up := math.Round(way.direction(g.along, 25)/5) * 5
	turns := g.next()
	ahead := math.Inf(1)
	if len(turns) > 0 {
		ahead = turns[0].metres
	}
	scale := scaleFor(ahead, g.mode)
	sin, cos := math.Sincos(up * degree)
	project := func(points []point) []dot {
		dots := make([]dot, len(points))
		for i, p := range points {
			x, y := p.from(middle)
			dots[i] = dot{ownerX + (x*cos-y*sin)/scale, ownerY - (x*sin+y*cos)/scale}
		}
		return dots
	}

	var c canvas
	c.paint(stroke(project(way.part(g.along-80*scale, g.along)), 6), 4)
	c.paint(stroke(project(way.part(g.along, g.along+260*scale)), 8), 9)
	if len(turns) > 0 && turns[0].kind != "arrive" {
		at := turns[0].at
		end := min(at+26*scale, way.length())
		bend := project(way.part(at-16*scale, end))
		if n := len(bend); n > 1 {
			c.paint(stroke(bend, 14), 0)
			c.paint(stroke(bend, 8), 15)
			// Looking back some way: the last corner of the line may be a tiny kink.
			tip, back := bend[n-1], project([]point{way.at(end - 8*scale)})[0]
			c.paint(fill(arrowhead(tip, math.Atan2(tip.x-back.x, back.y-tip.y)), 0), 15)
		}
	}
	if end := project([]point{way.at(way.length())})[0]; way.length()-g.along < 260*scale {
		c.paint(stroke([]dot{end, end}, 20), 0)
		c.paint(stroke([]dot{end, end}, 16), 15)
		c.paint(stroke([]dot{end, end}, 9), 0)
		c.paint(stroke([]dot{end, end}, 5), 15)
	}
	facing := 0.0
	if g.heading != nil {
		facing = (*g.heading - up) * degree
	}
	owner := pointer(dot{ownerX, ownerY}, facing)
	c.paint(fill(owner, 3), 0)
	c.paint(fill(owner, 0), 15)
	return c.png()
}

// scaleFor gives metres per pixel. The steps are coarse, so the picture does not
// breathe with every position, and the next manoeuvre stays in view.
func scaleFor(ahead float64, by mode) float64 {
	largest := 4.0
	if by == car {
		largest = 16
	}
	scale := 0.5
	for scale < largest && ahead/scale > 80 {
		scale *= 2
	}
	return scale
}

// pointer is the owner's place, a navigation arrow. angle 0 looks up.
func pointer(at dot, angle float64) []dot {
	return rotate(at, angle, dot{0, -13}, dot{9, 10}, dot{0, 5}, dot{-9, 10})
}

func arrowhead(at dot, angle float64) []dot {
	return rotate(at, angle, dot{0, -10}, dot{11, 4}, dot{-11, 4})
}

func rotate(at dot, angle float64, points ...dot) []dot {
	sin, cos := math.Sincos(angle)
	for i, p := range points {
		points[i] = dot{at.x + p.x*cos - p.y*sin, at.y + p.x*sin + p.y*cos}
	}
	return points
}
