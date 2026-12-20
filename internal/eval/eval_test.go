package eval

import (
	"math"
	"sync"
	"testing"
)

func TestGateZeroThresholdRejectsNoise(t *testing.T) {
	g := NewGate(0, 0.019, 1)
	if g.Admit(0.01) {
		t.Errorf("gain 0.01 within noise admitted")
	}
	if !g.Admit(0.05) {
		t.Errorf("gain 0.05 above 2-sigma floor rejected")
	}
}

func TestGateRolloutsHalveFloor(t *testing.T) {
	g1 := NewGate(0, 0.019, 1)
	g4 := NewGate(0, 0.019, 4)
	if math.Abs(g4.NoiseFloor()-g1.NoiseFloor()/2) > 1e-9 {
		t.Errorf("rollouts=4 floor %v not half of %v", g4.NoiseFloor(), g1.NoiseFloor())
	}
	if math.Abs(g1.NoiseFloor()-0.038) > 1e-9 {
		t.Errorf("floor %v != 2*0.019", g1.NoiseFloor())
	}
}

func TestGateWithinNoise(t *testing.T) {
	g := NewGate(0, 0.019, 1)
	if !g.WithinNoise(0.01) {
		t.Errorf("gain 0.01 not flagged within noise")
	}
	if !g.WithinNoise(-0.038) {
		t.Errorf("gain -0.038 not flagged within noise at the 2sd floor")
	}
	if g.WithinNoise(0.05) {
		t.Errorf("gain 0.05 flagged within noise")
	}
}

func TestGateRolloutsCoerced(t *testing.T) {
	g := NewGate(0, 0.019, 0)
	if g.Rollouts != 1 {
		t.Errorf("rollouts %d not coerced to 1", g.Rollouts)
	}
}

func TestDiagnosePaired(t *testing.T) {
	x := []Record{{Iteration: 1, Metric: 0.10}, {Iteration: 2, Metric: 0.20}, {Iteration: 3, Metric: 0.30}}
	y := []Record{{Iteration: 1, Metric: 0.05}, {Iteration: 2, Metric: 0.15}}
	tr := Diagnose(x, y)
	if tr.N != 2 {
		t.Fatalf("N = %d, want 2", tr.N)
	}
	if math.Abs(tr.MeanX-0.15) > 1e-9 || math.Abs(tr.MeanY-0.10) > 1e-9 || math.Abs(tr.Gap-0.05) > 1e-9 {
		t.Fatalf("means/gap wrong: %+v", tr)
	}
}

func TestDiagnoseEmpty(t *testing.T) {
	if tr := Diagnose(nil, nil); tr != (Transfer{}) {
		t.Errorf("empty input not zero: %+v", tr)
	}
	if tr := Diagnose([]Record{{Iteration: 1, Metric: 1}}, []Record{{Iteration: 2, Metric: 1}}); tr != (Transfer{}) {
		t.Errorf("no overlap not zero: %+v", tr)
	}
}

func TestChannelSeparation(t *testing.T) {
	c := NewChannel()
	c.AppendX(Record{Iteration: 1, Metric: 1})
	c.AppendY(Record{Iteration: 1, Metric: 2})
	if v := c.Visible(); len(v) != 1 || v[0].Metric != 1 {
		t.Errorf("Visible not X-only: %+v", v)
	}
	if s := c.Sealed(); len(s) != 1 || s[0].Metric != 2 {
		t.Errorf("Sealed not Y-only: %+v", s)
	}
	c.Reset()
	if len(c.Visible()) != 0 || len(c.Sealed()) != 0 {
		t.Errorf("Reset did not clear channels")
	}
}

func TestChannelConcurrent(t *testing.T) {
	c := NewChannel()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				c.AppendX(Record{Iteration: i, Metric: float64(j)})
				c.AppendY(Record{Iteration: i, Metric: float64(j)})
				_ = c.Visible()
				_ = c.Sealed()
			}
		}(i)
	}
	wg.Wait()
	if len(c.Visible()) != 400 || len(c.Sealed()) != 400 {
		t.Errorf("concurrent appends lost: X=%d Y=%d", len(c.Visible()), len(c.Sealed()))
	}
}
