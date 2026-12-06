package hub

import "time"

// The governor's thresholds. A tick slower than hotTick or a process over
// hotCPU of the machine sheds a step at once; it takes calmFor seconds
// under both calm values to climb back a step.
const (
	hotTick  = 25 * time.Millisecond
	hotCPU   = 0.80
	calmTick = 12 * time.Millisecond
	calmCPU  = 0.50
	calmFor  = 10
)

// governor picks the LOD 0 tick rate from the load, once a second: the
// configured rate, then 10 Hz, then 5 Hz. Lower rates coalesce more flips
// into each delta, so they cost less per flip. Above the soft connection
// cap the rate stays at 10 Hz or below; above the hard cap the hub
// refuses new connections and the page polls GET /v1/tile instead.
type governor struct {
	steps []int
	soft  int
	calm  int
}

func newGovernor(maxHz, soft int) *governor {
	steps := []int{maxHz}
	for _, hz := range []int{10, 5} {
		if hz < steps[len(steps)-1] {
			steps = append(steps, hz)
		}
	}
	return &governor{steps: steps, soft: soft}
}

// next returns the rate to run at after a second at cur that ended with st.
func (g *governor) next(cur int, st GlobalStats) int {
	i := g.step(cur)
	switch {
	case st.TickP99 > hotTick || st.CPU > hotCPU:
		g.calm = 0
		i = min(i+1, len(g.steps)-1)
	case st.TickP99 < calmTick && st.CPU < calmCPU:
		if g.calm++; g.calm >= calmFor && i > 0 {
			g.calm = 0
			i--
		}
	default:
		g.calm = 0
	}
	if st.Viewers > g.soft {
		i = max(i, g.step(10))
	}
	return g.steps[i]
}

// step is the index of the fastest step no faster than hz.
func (g *governor) step(hz int) int {
	for i, s := range g.steps {
		if s <= hz {
			return i
		}
	}
	return len(g.steps) - 1
}
