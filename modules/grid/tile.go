package grid

import (
	"encoding/hex"
	"hash/fnv"
	"net/http"
	"strconv"

	"github.com/fletchhq/billioncheckboxes/modules/grid/engine"
	"github.com/fletchhq/billioncheckboxes/modules/grid/proto"
)

// tile serves GET /v1/tile/{lod}/{tx}/{ty}: one TILE frame of obc.v1, the
// same bytes the WebSocket sends, for a page that cannot hold a socket
// while the server sheds load. LOD 0 is a base tile of bits; LOD 1 to 9 a
// density tile. Responses are cached for a second and carry an ETag.
func (m *Module) tile(w http.ResponseWriter, r *http.Request) {
	s, _ := m.current()
	if s == nil {
		w.Header().Set("Retry-After", "2")
		http.Error(w, "the grid is not open", http.StatusServiceUnavailable)
		return
	}
	lod, errL := strconv.Atoi(r.PathValue("lod"))
	tx, errX := strconv.Atoi(r.PathValue("tx"))
	ty, errY := strconv.Atoi(r.PathValue("ty"))
	if errL != nil || errX != nil || errY != nil || lod > proto.MaxLOD {
		http.NotFound(w, r)
		return
	}
	side := int(proto.LODSide(uint8(lod)))
	if tx >= side || ty >= side {
		http.NotFound(w, r)
		return
	}
	var body []byte
	if lod == 0 {
		var words [engine.WordsPerTile]uint64
		s.Grid().LoadTile(uint32(ty)<<9|uint32(tx), &words)
		body = proto.AppendTile(nil, uint16(tx), uint16(ty), 0, &words)
	} else {
		var cells [engine.DensityCells]uint8
		if err := s.Grid().Density(lod, tx, ty, &cells); err != nil {
			http.NotFound(w, r)
			return
		}
		body = proto.AppendDensity(nil, uint8(lod), uint16(tx), uint16(ty), 0, &cells)
	}
	sum := fnv.New64a()
	sum.Write(body)
	etag := `"` + hex.EncodeToString(sum.Sum(nil)) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "public, max-age=1")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, _ = w.Write(body)
}
