package eval

// Transfer is the generalization-gap diagnostic (paper Figure 11b): the mean
// metric per channel over paired iterations and the gap between them.
type Transfer struct {
	MeanX float64
	MeanY float64
	Gap   float64
	N     int
}

// Diagnose pairs records by Iteration (only iterations present in BOTH
// channels count), computes the mean Metric per channel, and reports
// Gap = MeanX - MeanY. N is the number of pairs. Empty or non-overlapping
// input returns the zero Transfer.
func Diagnose(x, y []Record) Transfer {
	if len(x) == 0 || len(y) == 0 {
		return Transfer{}
	}
	yByIter := make(map[int]float64, len(y))
	for _, r := range y {
		yByIter[r.Iteration] = r.Metric
	}
	var sumX, sumY float64
	var n int
	for _, r := range x {
		yv, ok := yByIter[r.Iteration]
		if !ok {
			continue
		}
		sumX += r.Metric
		sumY += yv
		n++
	}
	if n == 0 {
		return Transfer{}
	}
	t := Transfer{MeanX: sumX / float64(n), MeanY: sumY / float64(n), N: n}
	t.Gap = t.MeanX - t.MeanY
	return t
}
