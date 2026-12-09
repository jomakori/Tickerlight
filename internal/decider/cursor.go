package decider

// Persisted scan cursor: the index into Cfg.Symbols the next tick starts
// from. It survives a restart so a decider that was killed mid-universe
// resumes where it left off instead of re-scanning the head of the list.
//
// The write is atomic (temp file in the same directory, fsync, rename) so
// a crash can only leave the previous cursor or the new one, never a
// half-written file that would fail the next scan.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// DefaultCursorPath is where the scan cursor lives in production; the
// decider container mounts its state directory at /data.
const DefaultCursorPath = "/data/cursor.json"

// cursorFileMode matches the journal: group-readable, never world-readable.
const cursorFileMode = 0o640

// cursorState is the on-disk shape. It is versionless on purpose: one
// integer is the whole contract, and an unknown field is ignored.
type cursorState struct {
	Index int `json:"index"`
}

// readCursor returns the index the next scan starts from. A missing file
// is a fresh start at 0; an unreadable or corrupt file is an error, never
// a silent reset, because resetting would silently skip the tail of the
// universe.
func readCursor(path string) (int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("read cursor %s: %w", path, err)
	}
	var st cursorState
	if err := json.Unmarshal(raw, &st); err != nil {
		return 0, fmt.Errorf("parse cursor %s: %w", path, err)
	}
	if st.Index < 0 {
		return 0, fmt.Errorf("parse cursor %s: negative index %d", path, st.Index)
	}
	return st.Index, nil
}

// writeCursor persists the next scan index atomically.
func writeCursor(path string, index int) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".cursor-*.tmp")
	if err != nil {
		return fmt.Errorf("write cursor %s: %w", path, err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename

	if err := tmp.Chmod(cursorFileMode); err != nil {
		tmp.Close()
		return fmt.Errorf("write cursor %s: %w", path, err)
	}
	if err := json.NewEncoder(tmp).Encode(cursorState{Index: index}); err != nil {
		tmp.Close()
		return fmt.Errorf("write cursor %s: %w", path, err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("write cursor %s: %w", path, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write cursor %s: %w", path, err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("write cursor %s: %w", path, err)
	}
	return nil
}
