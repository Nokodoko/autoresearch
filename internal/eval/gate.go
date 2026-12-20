package eval

import "math"

// Gate is the noise-aware retention gate from the paper (§5.4 "Why the gate
// underperforms"): a zero-threshold gate sits inside measurement noise, so a
// candidate is admitted only when its gain clears both a minimum gain and a
// 2-sigma noise floor that shrinks with repeated rollouts.
type Gate struct {
	MinGain  float64
	NoiseSD  float64
	Rollouts int
}

// NewGate creates a retention gate. rollouts < 1 is coerced to 1.
func NewGate(minGain, noiseSD float64, rollouts int) *Gate {
	if rollouts < 1 {
		rollouts = 1
	}
	return &Gate{MinGain: minGain, NoiseSD: noiseSD, Rollouts: rollouts}
}

// Admit reports whether a gain is large enough to retain: it must exceed both
// MinGain and the 2-sigma noise floor. With rollouts=1 and MinGain=0 this
// reduces to gain > 2*NoiseSD.
func (g *Gate) Admit(gain float64) bool {
	return gain > g.MinGain && gain > g.NoiseFloor()
}

// NoiseFloor returns the 2-sigma noise floor: 2*NoiseSD/sqrt(Rollouts).
func (g *Gate) NoiseFloor() float64 {
	return 2 * g.NoiseSD / math.Sqrt(float64(g.Rollouts))
}

// WithinNoise reports whether |gain| <= NoiseFloor(); used for diagnostics
// (paper Figure 11c: admitted lessons that sit within measurement noise).
func (g *Gate) WithinNoise(gain float64) bool {
	return math.Abs(gain) <= g.NoiseFloor()
}
