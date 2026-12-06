// Package views holds the templates of the grid module.
package views

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "github.com/fletchhq/billioncheckboxes/ui/layouts"
)

// Boxes is the number of boxes in the grid.
const Boxes = 1 << 30

// The zoom range of a deep link: log2 of CSS pixels per box.
const (
	MinZoom = -8.0
	MaxZoom = 7.0
)

// Pos is a deep link's camera: the box at the center and, when HasZ, the
// zoom.
type Pos struct {
	X, Y int
	Z    float64
	HasZ bool
}

// String is the link's path segment, such as @16384,16384,5.9.
func (p Pos) String() string {
	s := "@" + strconv.Itoa(p.X) + "," + strconv.Itoa(p.Y)
	if p.HasZ {
		s += "," + strconv.FormatFloat(p.Z, 'f', 1, 64)
	}
	return s
}

// Index is the grid page. Its template is index.crest. The live numbers are
// the hub's latest sample, so the page shows real values before the
// WebSocket connects.
type Index struct {
	Checked      int64
	Viewers      int
	ClicksPerSec float64
	RSS          uint64
	MemTotal     uint64
	GCPauseP99   time.Duration

	// BaseURL is the public origin without a trailing slash; Path is the
	// page's own path, / or /@x,y,z.
	BaseURL string
	Path    string
	// At is the deep link's camera; nil on /, which shows the landing hero.
	At *Pos

	// BitsSize and CountersSize are the grid file's bitset and counter
	// pyramid, in bytes.
	BitsSize     int64
	CountersSize int64
}

// Landing reports whether the page opens on the landing hero.
func (i Index) Landing() bool { return i.At == nil }

// AtAttr is the deep link's camera for the client, "x,y" or "x,y,z".
func (i Index) AtAttr() string {
	if i.At == nil {
		return ""
	}
	return strings.TrimPrefix(i.At.String(), "@")
}

// CheckedText is the checked count with thousands separators.
func (i Index) CheckedText() string { return thousands(i.Checked) }

// CheckedRaw is the checked count for the client.
func (i Index) CheckedRaw() string { return strconv.FormatInt(i.Checked, 10) }

// PercentText is the share of boxes checked, as 1.381%.
func (i Index) PercentText() string {
	return strconv.FormatFloat(float64(i.Checked)*100/Boxes, 'f', 3, 64) + "%"
}

// ViewersText is the number of people connected.
func (i Index) ViewersText() string { return thousands(int64(i.Viewers)) }

// ClicksText is the toggles a second, rounded.
func (i Index) ClicksText() string { return thousands(int64(i.ClicksPerSec + 0.5)) }

// MemoryText is the process's resident memory, or the Go runtime's total
// where the OS does not report RSS.
func (i Index) MemoryText() string {
	if i.RSS > 0 {
		return Bytes(i.RSS)
	}
	return Bytes(i.MemTotal)
}

// GCText is the 99th percentile GC pause.
func (i Index) GCText() string { return Millis(i.GCPauseP99) }

// BitsText and CountersText size the grid file's two parts.
func (i Index) BitsText() string     { return Bytes(uint64(i.BitsSize)) }
func (i Index) CountersText() string { return Bytes(uint64(i.CountersSize)) }

// Title is the document title; a deep link names its box.
func (i Index) Title() string {
	if i.At != nil {
		return "One Billion Checkboxes · " + thousands(int64(i.At.X)) + ", " + thousands(int64(i.At.Y))
	}
	return "One Billion Checkboxes · 32,768 × 32,768 Live Grid"
}

// ShareTitle is the Open Graph and Twitter title.
func (i Index) ShareTitle() string { return "One Billion Checkboxes" }

// Description is the page's meta description.
func (i Index) Description() string {
	return "1,073,741,824 shared checkboxes in a 32,768 × 32,768 live multiplayer grid. One pure-Go binary, 128 MiB mmap bitset, WebGL2 canvas, built with Fletch."
}

// OGDescription is the Open Graph description.
func (i Index) OGDescription() string {
	return "A 32,768 × 32,768 live multiplayer checkbox grid (1,073,741,824 boxes) served from one pure-Go binary with a 128 MiB mmap bitset and WebGL2 canvas."
}

// TwitterDescription is the Twitter card description.
func (i Index) TwitterDescription() string {
	return "1,073,741,824 live multiplayer checkboxes on a single Go VPS. 128 MiB mmap bitset, 20 Hz binary WebSockets, WebGL2 canvas, live server metrics."
}

// ImageURL is the share image the grid.og job renders.
func (i Index) ImageURL() string { return i.BaseURL + "/og.png" }

// CanonicalURL is the page's absolute URL.
func (i Index) CanonicalURL() string { return i.BaseURL + i.Path }

// Bytes formats n in binary units: 128 MiB, 1.33 MiB, 812 KiB.
func Bytes(n uint64) string {
	f, unit := float64(n), "B"
	for _, u := range []string{"KiB", "MiB", "GiB"} {
		if f < 1024 {
			break
		}
		f, unit = f/1024, u
	}
	switch {
	case unit == "B":
		return strconv.FormatUint(n, 10) + " B"
	case f < 10:
		return strconv.FormatFloat(f, 'f', 2, 64) + " " + unit
	case f < 100:
		return strconv.FormatFloat(f, 'f', 1, 64) + " " + unit
	}
	return strconv.FormatFloat(f, 'f', 0, 64) + " " + unit
}

// Millis formats d in milliseconds with up to two decimals.
func Millis(d time.Duration) string {
	ms := float64(d) / float64(time.Millisecond)
	if ms < 10 {
		return fmt.Sprintf("%.2f ms", ms)
	}
	return fmt.Sprintf("%.0f ms", ms)
}

func thousands(n int64) string {
	s := strconv.FormatInt(n, 10)
	var b []byte
	for i, c := range []byte(s) {
		if i > 0 && (len(s)-i)%3 == 0 {
			b = append(b, ',')
		}
		b = append(b, c)
	}
	return string(b)
}
