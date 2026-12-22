package console

import (
	"errors"
	"strings"
	"testing"
)

// The picture was read back by the QR decoder of macOS, as were longer texts.
func TestQRPicture(t *testing.T) {
	q, err := newQR("veqri")
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, row := range q.dark {
		for _, dark := range row {
			b.WriteString(map[bool]string{true: "#", false: "."}[dark])
		}
		b.WriteByte('\n')
	}
	if got := b.String(); got != picture {
		t.Fatalf("got\n%s", got)
	}
}

const picture = `#######..#.##.#######
#.....#..###..#.....#
#.###.#.##.##.#.###.#
#.###.#..#.#..#.###.#
#.###.#...#.#.#.###.#
#.....#.....#.#.....#
#######.#.#.#.#######
........##.##........
###.########.##...#..
.#.#.#...##...#....##
#.##..#.#...#...#####
####...####...#....##
.#.####...#.#.#.##.##
........##.#.#.#.#..#
#######.#..#.###.####
#.....#.#.####.##....
#.###.#.####.###.#.##
#.###.#.......##.#.#.
#.###.#.#...#...#...#
#.....#.#.....#....#.
#######.#...#.#....##
`

func TestQRGrowsWithTheText(t *testing.T) {
	for length, size := range map[int]int{1: 21, 17: 21, 18: 25, 106: 37, 107: 41, 134: 41} {
		if q, err := newQR(strings.Repeat("a", length)); err != nil || q.size != size {
			t.Errorf("%d bytes: %+v, %v", length, q, err)
		}
	}
	if _, err := newQR(strings.Repeat("a", 135)); !errors.Is(err, errQRLong) {
		t.Errorf("135 bytes: %v", err)
	}
}
