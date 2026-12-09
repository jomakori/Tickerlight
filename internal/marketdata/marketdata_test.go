package marketdata

import (
	"errors"
	"fmt"
	"testing"
)

// TestIsNoBars pins that a source may wrap ErrNoBars with its own context:
// the decider's skip decision reads through errors.Is, so wrapping must
// keep working, and any other error must not be mistaken for "no bars".
func TestIsNoBars(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"sentinel", ErrNoBars, true},
		{"wrapped", fmt.Errorf("feed: %w", ErrNoBars), true},
		{"double wrapped", fmt.Errorf("retry: %w", fmt.Errorf("feed: %w", ErrNoBars)), true},
		{"nil", nil, false},
		{"other", errors.New("marketdata: timeout"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNoBars(tc.err); got != tc.want {
				t.Fatalf("IsNoBars(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}
