package grid

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"os"
	"path/filepath"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
)

// The share image: 1200 × 630, the whole grid as a density map in a
// square in the middle, in the dark theme's colors.
const (
	ogWidth, ogHeight = 1200, 630
	ogSquare          = 560
	ogLOD             = 7
)

var (
	ogCanvas = color.RGBA{0x0C, 0x0E, 0x12, 0xFF}
	ogEmpty  = color.RGBA{0x15, 0x18, 0x1E, 0xFF}
	ogFrame  = color.RGBA{0x39, 0x40, 0x4D, 0xFF}
	ogAmber  = color.RGBA{0xE6, 0x97, 0x2A, 0xFF}
)

func (m *Module) ogPath() string { return filepath.Join(filepath.Dir(m.opts.Path), "og.png") }

// RenderOG draws the share image from the LOD 7 densities and writes it
// to storage/og.png, which GET /og.png serves.
func (m *Module) RenderOG() error {
	s, _ := m.current()
	if s == nil {
		return errNotOpen
	}
	img, err := renderOG(s.Grid())
	if err != nil {
		return err
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return err
	}
	tmp := m.ogPath() + ".tmp"
	if err := os.WriteFile(tmp, buf.Bytes(), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.ogPath())
}

func renderOG(g *engine.Grid) (*image.RGBA, error) {
	n := engine.DensityTiles(ogLOD)
	side := n * engine.TileSide
	cells := make([]uint8, side*side)
	var tile [engine.DensityCells]uint8
	for dy := range n {
		for dx := range n {
			if err := g.Density(ogLOD, dx, dy, &tile); err != nil {
				return nil, err
			}
			for row := range engine.TileSide {
				copy(cells[(dy*engine.TileSide+row)*side+dx*engine.TileSide:], tile[row*engine.TileSide:(row+1)*engine.TileSide])
			}
		}
	}
	img := image.NewRGBA(image.Rect(0, 0, ogWidth, ogHeight))
	for i := 0; i < len(img.Pix); i += 4 {
		copy(img.Pix[i:i+4], []uint8{ogCanvas.R, ogCanvas.G, ogCanvas.B, ogCanvas.A})
	}
	x0, y0 := (ogWidth-ogSquare)/2, (ogHeight-ogSquare)/2
	for y := -1; y <= ogSquare; y++ {
		for x := -1; x <= ogSquare; x++ {
			if x < 0 || y < 0 || x == ogSquare || y == ogSquare {
				img.SetRGBA(x0+x, y0+y, ogFrame)
				continue
			}
			q := cells[(y*side/ogSquare)*side+x*side/ogSquare]
			img.SetRGBA(x0+x, y0+y, densityColor(q))
		}
	}
	return img, nil
}

// densityColor shades a quantized density from the empty box color to
// amber. The square root lifts sparse cells, so a lone checked box shows.
func densityColor(q uint8) color.RGBA {
	if q == 0 {
		return ogEmpty
	}
	t := 0.35 + 0.65*math.Sqrt(float64(q)/255)
	mix := func(a, b uint8) uint8 { return uint8(float64(a) + (float64(b)-float64(a))*t + 0.5) }
	return color.RGBA{mix(ogEmpty.R, ogAmber.R), mix(ogEmpty.G, ogAmber.G), mix(ogEmpty.B, ogAmber.B), 0xFF}
}

// ogImage serves the share image that the grid.og job last rendered.
func (m *Module) ogImage(w http.ResponseWriter, r *http.Request) {
	f, err := os.Open(m.ogPath())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.ServeContent(w, r, "og.png", st.ModTime(), f)
}
