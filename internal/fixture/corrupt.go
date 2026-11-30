package fixture

import (
	"encoding/binary"
	"fmt"
	"os"
)

func truncateLastBox(path string, full []byte) error {
	if indexOf(full, []byte("moov")) < 4 {
		return fmt.Errorf("fixture: moov marker not found")
	}
	out := make([]byte, len(full)-64)
	copy(out, full[:len(full)-64])
	return os.WriteFile(path, out, 0o644)
}

// corruptOneOffset rewrites the first co64 chunk offset of badtable.mov in
// place to point beyond the file. The container structure stays parseable;
// only the sample table becomes invalid.
func corruptOneOffset(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	marker := []byte("co64")
	idx := indexOf(b, marker)
	if idx < 0 {
		return fmt.Errorf("fixture: co64 marker not found")
	}
	// layout: 'co64' (4) + version/flags (4) + entry_count (4) + offset0 (8)
	pos := idx + 4 + 4 + 4
	if pos+8 > len(b) {
		return fmt.Errorf("fixture: co64 entry beyond file")
	}
	binary.BigEndian.PutUint64(b[pos:], uint64(len(b))+4096)
	return os.WriteFile(path, b, 0o644)
}

func indexOf(haystack, needle []byte) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if string(haystack[i:i+len(needle)]) == string(needle) {
			return i
		}
	}
	return -1
}
