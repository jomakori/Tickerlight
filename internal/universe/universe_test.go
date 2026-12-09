package universe

import (
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// tokenRE is the alphabet the Yahoo chart endpoint accepts for a symbol: upper
// case letters and digits, with a hyphen for class shares (BRK-B).
var tokenRE = regexp.MustCompile(`^[A-Z0-9-]+$`)

// TestSP500 pins the constituent list itself: it must stay large enough to be
// the S&P 500, sorted, free of duplicates, and spelled in the hyphen form the
// data source expects.
func TestSP500(t *testing.T) {
	if len(sp500) < 490 {
		t.Fatalf("sp500 has %d symbols, want at least 490", len(sp500))
	}
	if !sort.StringsAreSorted(sp500) {
		t.Error("sp500 is not sorted ascending")
	}
	seen := make(map[string]bool, len(sp500))
	for i, sym := range sp500 {
		if !tokenRE.MatchString(sym) {
			t.Errorf("sp500[%d] = %q, want ^[A-Z0-9-]+$", i, sym)
		}
		if seen[sym] {
			t.Errorf("sp500[%d] = %q is a duplicate", i, sym)
		}
		seen[sym] = true
	}
}

func TestParseSp500(t *testing.T) {
	for _, spec := range []string{"sp500", "SP500", "  SP500  "} {
		got, err := Parse(spec)
		if err != nil {
			t.Fatalf("Parse(%q) error: %v", spec, err)
		}
		if !reflect.DeepEqual(got, sp500) {
			t.Fatalf("Parse(%q) returned %d symbols, want the %d constituent list", spec, len(got), len(sp500))
		}
	}
}

// TestParseSp500ReturnsCopy guards the package's list: a caller that sorts or
// edits the returned slice must not reorder or shrink the universe for every
// later caller.
func TestParseSp500ReturnsCopy(t *testing.T) {
	first := sp500[0]

	got, err := Parse("sp500")
	if err != nil {
		t.Fatalf("Parse(sp500) error: %v", err)
	}
	got[0] = "XXXX"

	if sp500[0] != first {
		t.Fatalf("Parse(sp500) returned the package slice; sp500[0] is now %q", sp500[0])
	}
}

func TestParseList(t *testing.T) {
	tests := []struct {
		name string
		spec string
		want []string
	}{
		{"single", "aapl", []string{"AAPL"}},
		{"trims and uppercases", " aapl , msft ", []string{"AAPL", "MSFT"}},
		{"keeps first order", "msft,aapl,msft,AAPL", []string{"MSFT", "AAPL"}},
		{"class shares stay hyphenated", " brk-b , bf-b ", []string{"BRK-B", "BF-B"}},
		{"one symbol with surrounding space", "  spy  ", []string{"SPY"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.spec)
			if err != nil {
				t.Fatalf("Parse(%q) error: %v", tt.spec, err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Parse(%q) = %v, want %v", tt.spec, got, tt.want)
			}
		})
	}
}

func TestParseEmptySymbol(t *testing.T) {
	for _, spec := range []string{"", " ", "AAPL,,MSFT", "AAPL, ,MSFT", ",", "AAPL,", "  ,AAPL"} {
		t.Run(strconv.Quote(spec), func(t *testing.T) {
			got, err := Parse(spec)
			if err == nil {
				t.Fatalf("Parse(%q) = %v, want an empty-symbol error", spec, got)
			}
			if !errors.Is(err, ErrEmptySymbol) {
				t.Fatalf("Parse(%q) error = %v, want ErrEmptySymbol", spec, err)
			}
			if !strings.Contains(err.Error(), "empty symbol") {
				t.Fatalf("Parse(%q) error = %q, want it to name the empty symbol", spec, err)
			}
			if got != nil {
				t.Fatalf("Parse(%q) returned symbols %v alongside its error", spec, got)
			}
		})
	}
}
