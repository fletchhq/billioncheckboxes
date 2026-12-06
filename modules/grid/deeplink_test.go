package grid

import (
	"testing"

	"github.com/fletchhq/billioncheckboxes/modules/grid/views"
)

func TestParsePos(t *testing.T) {
	for in, want := range map[string]views.Pos{
		"@16384,16384":     {X: 16384, Y: 16384},
		"@0,32767,5.9":     {X: 0, Y: 32767, Z: 5.9, HasZ: true},
		"@1,2,-4.5":        {X: 1, Y: 2, Z: -4.5, HasZ: true},
		"@16384,16384,12":  {X: 16384, Y: 16384, Z: views.MaxZoom, HasZ: true},
		"@16384,16384,-12": {X: 16384, Y: 16384, Z: views.MinZoom, HasZ: true},
	} {
		got, ok := ParsePos(in)
		if !ok || got != want {
			t.Errorf("ParsePos(%q) = %+v, %v; want %+v", in, got, ok, want)
		}
	}
	for _, in := range []string{"@32768,0", "@0,32768", "@1", "@1,2,3,4", "@a,b"} {
		if p, ok := ParsePos(in); ok {
			t.Errorf("ParsePos(%q) = %+v, want rejected", in, p)
		}
	}
	if s := (views.Pos{X: 3, Y: 4, Z: 5.94, HasZ: true}).String(); s != "@3,4,5.9" {
		t.Errorf("Pos.String = %q", s)
	}
}
