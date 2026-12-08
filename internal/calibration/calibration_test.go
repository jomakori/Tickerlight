package calibration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPercentileOf(t *testing.T) {
	values := []float64{10, 20, 30, 40, 50}
	cases := []struct {
		name string
		p    float64
		want float64
		ok   bool
	}{
		{"min", 0, 10, true},
		{"max", 1, 50, true},
		{"median", 0.5, 30, true},
		{"p90", 0.9, 46, true},
		{"empty", 0.5, 0, false},
		{"below range", -0.1, 0, false},
		{"above range", 1.1, 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			vals := values
			if tc.name == "empty" {
				vals = nil
			}
			got, ok := PercentileOf(vals, tc.p)
			if ok != tc.ok {
				t.Fatalf("ok = %v, want %v", ok, tc.ok)
			}
			if ok && got != tc.want {
				t.Fatalf("PercentileOf = %v, want %v", got, tc.want)
			}
		})
	}
}

// journalLineJSON builds one decisions-journal line with the given choice
// and P(choice), or a line with no jev object when choice is empty.
func journalLineJSON(t *testing.T, choice string, pChoice float64) string {
	t.Helper()
	if choice == "" {
		b, err := json.Marshal(map[string]any{"ts": "2026-01-01T00:00:00Z"})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	other := 1 - pChoice
	probs := map[string]float64{choice: pChoice}
	if choice == "buy" {
		probs["sell"] = other
	} else {
		probs["buy"] = other
	}
	b, err := json.Marshal(map[string]any{
		"ts":  "2026-01-01T00:00:00Z",
		"jev": map[string]any{"choice": choice, "probabilities": probs},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeJournal(t *testing.T, lines []string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "decisions.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, l := range lines {
		if _, err := f.WriteString(l + "\n"); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestFromJournal120UsableLines(t *testing.T) {
	var lines []string
	// 120 usable buy/sell lines with P(choice) stepping from 0.50 to 0.6938.
	for i := 0; i < 120; i++ {
		p := 0.50 + float64(i)*0.001625
		choice := "buy"
		if i%2 == 1 {
			choice = "sell"
		}
		lines = append(lines, journalLineJSON(t, choice, p))
	}
	path := writeJournal(t, lines)

	th, err := FromJournal(path, 0.90, 200)
	if err != nil {
		t.Fatalf("FromJournal() error: %v", err)
	}
	if th.Samples != 120 {
		t.Fatalf("Samples = %d, want 120", th.Samples)
	}
	if th.Percentile <= 0.50 || th.Percentile >= 0.70 {
		t.Fatalf("Percentile = %v, want within sample range", th.Percentile)
	}
	if th.Effective != th.Percentile {
		t.Fatalf("Effective = %v, want %v", th.Effective, th.Percentile)
	}
}

func TestFromJournalBelow50SamplesFallsBack(t *testing.T) {
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, journalLineJSON(t, "buy", 0.60))
	}
	path := writeJournal(t, lines)

	th, err := FromJournal(path, 0.90, 200)
	if err != nil {
		t.Fatalf("FromJournal() error: %v", err)
	}
	if th.Samples != 0 || th.Percentile != 0 || th.Effective != 0 {
		t.Fatalf("th = %+v, want zero-value fallback", th)
	}
}

func TestFromJournalMissingFile(t *testing.T) {
	th, err := FromJournal(filepath.Join(t.TempDir(), "nope.jsonl"), 0.90, 200)
	if err != nil {
		t.Fatalf("FromJournal() error: %v", err)
	}
	if th.Samples != 0 {
		t.Fatalf("Samples = %d, want 0", th.Samples)
	}
}

func TestFromJournalSkipsHoldAndMalformedLines(t *testing.T) {
	var lines []string
	for i := 0; i < 60; i++ {
		lines = append(lines, journalLineJSON(t, "buy", 0.60))
	}
	lines = append(lines, journalLineJSON(t, "hold", 0.60)) // excluded: not buy/sell
	lines = append(lines, "{not json")                      // malformed, skipped
	lines = append(lines, journalLineJSON(t, "", 0))        // no jev object
	path := writeJournal(t, lines)

	th, err := FromJournal(path, 0.90, 200)
	if err != nil {
		t.Fatalf("FromJournal() error: %v", err)
	}
	if th.Samples != 60 {
		t.Fatalf("Samples = %d, want 60 (hold/malformed/no-jev excluded)", th.Samples)
	}
}

func TestFromJournalWindowKeepsLastN(t *testing.T) {
	var lines []string
	for i := 0; i < 80; i++ {
		lines = append(lines, journalLineJSON(t, "buy", 0.50)) // outside window
	}
	for i := 0; i < 60; i++ {
		lines = append(lines, journalLineJSON(t, "buy", 0.90)) // last 60, inside window
	}
	path := writeJournal(t, lines)

	th, err := FromJournal(path, 0.90, 60)
	if err != nil {
		t.Fatalf("FromJournal() error: %v", err)
	}
	if th.Samples != 60 {
		t.Fatalf("Samples = %d, want 60", th.Samples)
	}
	if th.Percentile < 0.85 {
		t.Fatalf("Percentile = %v, want near 0.90 (window should drop the 0.50 lines)", th.Percentile)
	}
}
