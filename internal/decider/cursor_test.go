package decider

import (
	"os"
	"path/filepath"
	"testing"
)

// TestNextCursor pins the wrap arithmetic directly: the cursor moves by
// the batch size and never leaves [0, universe).
func TestNextCursor(t *testing.T) {
	cases := []struct {
		index, batch, universe, want int
	}{
		{0, 4, 10, 4},
		{4, 4, 10, 8},
		{8, 4, 10, 2},
		{0, 10, 10, 0},
		{9, 10, 10, 9}, // capped batches of one land on the next name
		{0, 1, 1, 0},
		{3, 4, 0, 0}, // an empty universe cannot move anywhere
	}
	for _, tc := range cases {
		if got := nextCursor(tc.index, tc.batch, tc.universe); got != tc.want {
			t.Errorf("nextCursor(%d, %d, %d) = %d, want %d", tc.index, tc.batch, tc.universe, got, tc.want)
		}
	}
}

// TestReadCursorMissingIsZero: a fresh deployment has no cursor file and
// must start at the head of the universe, not fail.
func TestReadCursorMissingIsZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cursor.json")
	index, err := readCursor(path)
	if err != nil {
		t.Fatalf("readCursor(missing) error = %v, want nil", err)
	}
	if index != 0 {
		t.Fatalf("readCursor(missing) = %d, want 0", index)
	}
}

// TestReadCursorRejectsBadFiles: a corrupt or negative cursor is an
// error, never a silent reset that would skip the tail of the universe.
func TestReadCursorRejectsBadFiles(t *testing.T) {
	cases := map[string]string{
		"garbage":  "{not json",
		"negative": `{"index":-1}`,
		"trailing": `{"index":3} {"index":4}`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "cursor.json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readCursor(path); err == nil {
				t.Fatalf("readCursor(%s) error = nil, want error", body)
			}
		})
	}
}

// TestWriteCursorIsAtomicAndPrivate: the write replaces the file in one
// rename (no temp file survives) and is not world-readable.
func TestWriteCursorIsAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "cursor.json")

	if err := writeCursor(path, 7); err != nil {
		t.Fatal(err)
	}
	if err := writeCursor(path, 9); err != nil {
		t.Fatal(err)
	}

	index, err := readCursor(path)
	if err != nil {
		t.Fatal(err)
	}
	if index != 9 {
		t.Fatalf("cursor = %d, want 9 (second write must replace the first)", index)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != cursorFileMode {
		t.Fatalf("cursor mode = %o, want %o", perm, cursorFileMode)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("cursor dir = %v, want only cursor.json (temp file leaked)", names)
	}
}

// TestWriteCursorMissingDirErrors: no directory means no cursor, and the
// caller must see the error rather than believing the write landed.
func TestWriteCursorMissingDirErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent", "cursor.json")
	if err := writeCursor(path, 1); err == nil {
		t.Fatal("writeCursor into a missing directory returned nil, want error")
	}
}
