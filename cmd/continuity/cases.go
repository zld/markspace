package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"continuity/internal/fault"
	"continuity/internal/safe"
)

// printError emits a machine-readable line carrying the stable code and
// any available location, followed by the human-readable message.
func printError(err error) {
	var fe *fault.Error
	if asFault(err, &fe) {
		_ = json.NewEncoder(os.Stderr).Encode(struct {
			Code   string `json:"code"`
			Path   string `json:"path,omitempty"`
			Track  int    `json:"track,omitempty"`
			Offset int64  `json:"offset,omitempty"`
		}{Code: fe.Code, Path: fe.Path, Track: fe.Track, Offset: fe.Offset})
	}
	fmt.Fprintln(os.Stderr, "verify failed:", err)
}

func asFault(err error, target **fault.Error) bool {
	for err != nil {
		if fe, ok := err.(*fault.Error); ok {
			*target = fe
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

func parseInt(s string) (int, error) {
	n, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("not an integer: %q", s)
	}
	return n, nil
}

// prepareTruncatedCase exposes only the generated truncated clip inside a
// scratch directory, so the pipeline's discovery picks it up and must
// reject it with a located truncation error.
func prepareTruncatedCase(flags verifyFlags) (string, error) {
	src, err := safe.Join(flags.input, filepath.Join("cases", "truncated.mp4"))
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(src); err != nil {
		return "", fmt.Errorf("truncated fixture missing (run fixturegen first): %w", err)
	}
	if err := os.MkdirAll(flags.out, 0o755); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp(flags.out, "truncated-*")
	if err != nil {
		return "", err
	}
	dst, err := safe.Join(dir, "truncated.mp4")
	if err != nil {
		return "", err
	}
	raw, err := os.ReadFile(src)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		return "", err
	}
	return dir, nil
}

// prepareReplaceCase mutates a top-level segment in place so a resumed
// run observes the same path with a new fingerprint. Because the journal
// and cache are keyed by the same absolute path, the run detects the
// changed fingerprint, invalidates the cached render and reprocesses the
// replaced segment before recovering. Regenerate the demo fixtures
// afterwards to restore the pristine input.
func prepareReplaceCase(flags verifyFlags) error {
	target, err := safe.Join(flags.input, "seg-002.mp4")
	if err != nil {
		return err
	}
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("replace target missing (run fixturegen first): %w", err)
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return err
	}
	// Flip bytes in the ftyp minor-version field (offset 12..16). This
	// changes the whole and container fingerprints while leaving a valid,
	// parseable container whose media payload is untouched.
	if len(raw) < 16 {
		return fmt.Errorf("replace target too small")
	}
	raw[12] ^= 0xFF
	raw[13] ^= 0x01
	if err := os.WriteFile(target, raw, info.Mode()); err != nil {
		return err
	}
	return nil
}
