package results

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sync"
	"time"
)

// Result represents a single experiment result.
type Result struct {
	Timestamp    time.Time `json:"timestamp"`
	Iteration    int       `json:"iteration"`
	Channel      int       `json:"channel"`
	Commit       string    `json:"commit"`
	MetricName   string    `json:"metric_name"`
	MetricValue  float64   `json:"metric_value"`
	BestMetric   float64   `json:"best_metric"`
	Status       string    `json:"status"` // keep, discard, crash, conflict
	DurationSecs float64   `json:"duration_seconds"`
	Description  string    `json:"description"`
	PatchSummary string    `json:"patch_summary"`
	Worktree     string    `json:"worktree"`
	Error        string    `json:"error"`
	Fingerprint  string    `json:"fingerprint,omitempty"` // content hash of the proposed target file (dedupe)
	Host         string    `json:"host,omitempty"`        // host ID the metric was measured on (host-scoped dedupe)

	// SecondOpinionMetric is the independent re-measurement taken before
	// keeping a candidate (second-opinion re-check, Recurva Finding 3).
	// Zero when the re-check did not run or did not confirm.
	SecondOpinionMetric float64 `json:"second_opinion_metric,omitempty"`
}

// Log manages the append-only JSONL results file.
type Log struct {
	path string
	file *os.File
	mu   sync.Mutex
}

// NewLog opens or creates the results log file.
func NewLog(path string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening results log %s: %w", path, err)
	}
	return &Log{path: path, file: f}, nil
}

// Close closes the log file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.file != nil {
		return l.file.Close()
	}
	return nil
}

// Append writes a result to the log. Thread-safe.
func (l *Log) Append(r Result) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	if r.Timestamp.IsZero() {
		r.Timestamp = time.Now().UTC()
	}

	data, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("marshaling result: %w", err)
	}

	if _, err := l.file.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("writing result: %w", err)
	}
	return l.file.Sync()
}

// ReadAll reads all results from the log file.
func (l *Log) ReadAll() ([]Result, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	f, err := os.Open(l.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var results []Result
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var r Result
		if err := json.Unmarshal(line, &r); err != nil {
			continue // skip malformed lines
		}
		results = append(results, r)
	}
	return results, scanner.Err()
}

// ReadLast reads the last N results.
func (l *Log) ReadLast(n int) ([]Result, error) {
	all, err := l.ReadAll()
	if err != nil {
		return nil, err
	}
	if n >= len(all) {
		return all, nil
	}
	return all[len(all)-n:], nil
}

// BestResult returns the result with the best metric value for the given
// direction. For "minimize", best = lowest kept value; for "maximize", best =
// highest kept value. Any other direction is treated as minimize.
func (l *Log) BestResult(direction string) (Result, error) {
	all, err := l.ReadAll()
	if err != nil {
		return Result{}, err
	}
	if len(all) == 0 {
		return Result{}, fmt.Errorf("no results found")
	}

	best := all[0]
	for _, r := range all[1:] {
		if r.Status != "keep" {
			continue
		}
		if direction == "maximize" {
			if r.MetricValue > best.MetricValue {
				best = r
			}
		} else if r.MetricValue < best.MetricValue {
			best = r
		}
	}
	return best, nil
}

// Stats holds summary statistics.
type Stats struct {
	Total          int
	Kept           int
	Discarded      int
	Crashed        int
	Conflicts      int
	KeepRate       float64
	BestMetric     float64
	BaselineMetric float64
	Improvement    float64
	ImprovementPct float64
}

// ComputeStats calculates summary statistics from results. direction selects
// the optimization sense: "maximize" treats the largest kept value as best and
// computes improvement as best - baseline; any other value (including "")
// keeps the minimize semantics (best = smallest kept value, improvement =
// baseline - best).
func ComputeStats(all []Result, direction string) Stats {
	s := Stats{Total: len(all)}
	if len(all) == 0 {
		return s
	}

	s.BaselineMetric = all[0].MetricValue
	maximize := direction == "maximize"
	if maximize {
		s.BestMetric = math.Inf(-1)
	} else {
		s.BestMetric = math.Inf(1)
	}

	for _, r := range all {
		switch r.Status {
		case "keep":
			s.Kept++
		case "discard":
			s.Discarded++
		case "crash":
			s.Crashed++
		case "conflict":
			s.Conflicts++
		}
		if r.Status != "keep" {
			continue
		}
		if maximize {
			if r.MetricValue > s.BestMetric {
				s.BestMetric = r.MetricValue
			}
		} else if r.MetricValue < s.BestMetric {
			s.BestMetric = r.MetricValue
		}
	}

	if math.IsInf(s.BestMetric, 1) || math.IsInf(s.BestMetric, -1) {
		s.BestMetric = s.BaselineMetric
	}

	decided := s.Kept + s.Discarded
	if decided > 0 {
		s.KeepRate = float64(s.Kept) / float64(decided)
	}

	if maximize {
		s.Improvement = s.BestMetric - s.BaselineMetric
	} else {
		s.Improvement = s.BaselineMetric - s.BestMetric
	}
	if s.BaselineMetric != 0 {
		s.ImprovementPct = s.Improvement / s.BaselineMetric
	}

	return s
}
