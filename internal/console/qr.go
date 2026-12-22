package console

import (
	"errors"
	"fmt"
	"strings"
)

// A QR code of up to 134 bytes: byte mode, error correction level L, versions 1
// to 6. That is enough for a pairing link on a clean screen, and these versions
// need neither version bits nor more than one alignment pattern.

// qrVersions[v] holds the data and correction bytes of one block; version 6 has
// two such blocks, the others one.
var qrVersions = [...]struct{ data, check int }{1: {19, 7}, 2: {34, 10}, 3: {55, 15}, 4: {80, 20}, 5: {108, 26}, 6: {68, 18}}

type qrCode struct {
	size  int
	dark  [][]bool
	fixed [][]bool // patterns and format bits, which carry no data
}

var errQRLong = errors.New("the text is too long for a QR code")

func newQR(text string) (*qrCode, error) {
	for version := 1; version < len(qrVersions); version++ {
		blocks := 1 + version/6
		if len(text)+2 > qrVersions[version].data*blocks {
			continue
		}
		q := &qrCode{size: 17 + 4*version}
		q.dark, q.fixed = make([][]bool, q.size), make([][]bool, q.size)
		for y := range q.size {
			q.dark[y], q.fixed[y] = make([]bool, q.size), make([]bool, q.size)
		}
		q.patterns(version)
		q.data(qrBytes(text, version, blocks))
		q.mask()
		return q, nil
	}
	return nil, errQRLong
}

// qrBytes returns the data blocks and then their correction, both interleaved.
func qrBytes(text string, version, blocks int) []byte {
	form := qrVersions[version]
	// Mode 4 (bytes), an 8-bit length, the text, a 4-bit terminator.
	data := append(append([]byte{4, byte(len(text))}, text...), 0)
	for i := range data[:len(data)-1] {
		data[i] = data[i]<<4 | data[i+1]>>4
	}
	data = data[:len(data)-1]
	for pad := byte(0xEC); len(data) < form.data*blocks; pad ^= 0xEC ^ 0x11 {
		data = append(data, pad)
	}
	var out []byte
	for i := range form.data {
		for b := range blocks {
			out = append(out, data[b*form.data+i])
		}
	}
	checks := make([][]byte, blocks)
	for b := range blocks {
		checks[b] = reedSolomon(data[b*form.data:(b+1)*form.data], form.check)
	}
	for i := range form.check {
		for b := range blocks {
			out = append(out, checks[b][i])
		}
	}
	return out
}

// reedSolomon returns the remainder of data divided by the generator polynomial
// of the given degree, over GF(256) with the polynomial 0x11D.
func reedSolomon(data []byte, degree int) []byte {
	generator := make([]byte, degree) // without the leading 1
	generator[degree-1] = 1
	root := byte(1)
	for range degree {
		for i := range generator {
			generator[i] = gfMul(generator[i], root)
			if i+1 < degree {
				generator[i] ^= generator[i+1]
			}
		}
		root = gfMul(root, 2)
	}
	rest := make([]byte, degree)
	for _, b := range data {
		factor := b ^ rest[0]
		copy(rest, rest[1:])
		rest[degree-1] = 0
		for i := range rest {
			rest[i] ^= gfMul(generator[i], factor)
		}
	}
	return rest
}

func gfMul(a, b byte) byte {
	var product int
	for i := 7; i >= 0; i-- {
		product = product<<1 ^ product>>7*0x11D
		product ^= int(b>>i&1) * int(a)
	}
	return byte(product)
}

func (q *qrCode) set(x, y int, dark bool) { q.dark[y][x], q.fixed[y][x] = dark, true }

func (q *qrCode) patterns(version int) {
	for i := range q.size {
		q.set(i, 6, i%2 == 0)
		q.set(6, i, i%2 == 0)
	}
	for _, corner := range [][2]int{{3, 3}, {q.size - 4, 3}, {3, q.size - 4}} {
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y, ring := corner[0]+dx, corner[1]+dy, max(dx, -dx, dy, -dy)
				if x >= 0 && x < q.size && y >= 0 && y < q.size {
					q.set(x, y, ring != 2 && ring != 4)
				}
			}
		}
	}
	if version > 1 {
		for dy := -2; dy <= 2; dy++ {
			for dx := -2; dx <= 2; dx++ {
				q.set(q.size-7+dx, q.size-7+dy, max(dx, -dx, dy, -dy) != 1)
			}
		}
	}
	q.format(0) // reserves the place
}

// format writes the correction level and the mask, twice.
func (q *qrCode) format(mask int) {
	data := 1<<3 | mask // 1 is level L
	rest := data
	for range 10 {
		rest = rest<<1 ^ rest>>9*0x537
	}
	bits := (data<<10 | rest) ^ 0x5412
	bit := func(i int) bool { return bits>>i&1 == 1 }
	for i := range 6 {
		q.set(8, i, bit(i))
		q.set(5-i, 8, bit(i+9))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := range 8 {
		q.set(q.size-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, q.size-15+i, bit(i))
	}
	q.set(8, q.size-8, true)
}

// data fills the free modules in two-wide columns, from the right, up and down
// in turn.
func (q *qrCode) data(bytes []byte) {
	i := 0
	for right := q.size - 1; right > 0; right -= 2 {
		if right == 6 {
			right--
		}
		for step := range q.size {
			y := step
			if (right+1)&2 == 0 {
				y = q.size - 1 - step
			}
			for x := right; x > right-2; x-- {
				if !q.fixed[y][x] && i < len(bytes)*8 {
					q.dark[y][x] = bytes[i/8]>>(7-i%8)&1 == 1
					i++
				}
			}
		}
	}
}

var qrMasks = [8]func(x, y int) bool{
	func(x, y int) bool { return (x+y)%2 == 0 },
	func(x, y int) bool { return y%2 == 0 },
	func(x, y int) bool { return x%3 == 0 },
	func(x, y int) bool { return (x+y)%3 == 0 },
	func(x, y int) bool { return (x/3+y/2)%2 == 0 },
	func(x, y int) bool { return x*y%2+x*y%3 == 0 },
	func(x, y int) bool { return (x*y%2+x*y%3)%2 == 0 },
	func(x, y int) bool { return ((x+y)%2+x*y%3)%2 == 0 },
}

// mask applies the pattern that leaves the fewest one-coloured areas, which are
// what makes a code hard to read.
func (q *qrCode) mask() {
	best, least := 0, -1
	for i := range qrMasks {
		q.toggle(i)
		if areas := q.areas(); least < 0 || areas < least {
			best, least = i, areas
		}
		q.toggle(i)
	}
	q.toggle(best)
	q.format(best)
}

func (q *qrCode) toggle(mask int) {
	for y := range q.size {
		for x := range q.size {
			if !q.fixed[y][x] && qrMasks[mask](x, y) {
				q.dark[y][x] = !q.dark[y][x]
			}
		}
	}
}

// areas scores runs of five and more and two-by-two squares, as the standard
// does.
func (q *qrCode) areas() int {
	score := 0
	for a := range q.size {
		row, column := 0, 0
		for b := range q.size {
			if b > 0 && q.dark[a][b] == q.dark[a][b-1] {
				row++
			} else {
				row = 1
			}
			if b > 0 && q.dark[b][a] == q.dark[b-1][a] {
				column++
			} else {
				column = 1
			}
			for _, run := range []int{row, column} {
				if run == 5 {
					score += 3
				} else if run > 5 {
					score++
				}
			}
			if a > 0 && b > 0 && q.dark[a][b] == q.dark[a-1][b] && q.dark[a][b] == q.dark[a][b-1] && q.dark[a][b] == q.dark[a-1][b-1] {
				score += 3
			}
		}
	}
	return score
}

// path draws the dark modules as an SVG path with one unit per module.
func (q *qrCode) path() string {
	var b strings.Builder
	for y := range q.size {
		for x := 0; x < q.size; x++ {
			from := x
			for x < q.size && q.dark[y][x] {
				x++
			}
			if x > from {
				fmt.Fprintf(&b, "M%d %dh%dv1h-%dz", from, y, x-from, x-from)
			}
		}
	}
	return b.String()
}
