package manifest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
)

// Write serializes the manifest deterministically. Struct field order defines
// key order and indentation is fixed, so two runs over identical samples
// produce byte-identical files.
func Write(dir string, m *Manifest) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return "", err
	}
	data = append(data, '\n')
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// Summary renders the script-comparable key=value summary printed by the CLI.
// Field order is part of the contract and must stay stable.
func Summary(m *Manifest) string {
	var b bytes.Buffer
	write := func(k string, v any) {
		b.WriteString(k)
		b.WriteByte('=')
		switch val := v.(type) {
		case string:
			b.WriteString(val)
		case int:
			b.WriteString(itoa(int64(val)))
		case int64:
			b.WriteString(itoa(val))
		case uint64:
			b.WriteString(utoa(val))
		case float64:
			b.WriteString(ftoa(val))
		}
		b.WriteByte('\n')
	}
	write("segment_count", m.SegmentCount)
	write("renditions", len(m.RenditionIDs))
	write("alignment_error_ticks", m.AlignmentError)
	write("common_clock_hz", m.CommonClockHz)
	write("frame_hash", m.Stats.FrameHash)
	write("segment_hash", m.Stats.SegmentHash)
	write("pixel_mean", m.Stats.PixelMean)
	write("audio_peak_dbfs", m.Stats.AudioPeakDBFS)
	return b.String()
}

func utoa(v uint64) string {
	if v == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	return string(b[i:])
}

func ftoa(v float64) string {
	// Fixed four-decimal rendering keeps output deterministic and comparable.
	return strconv.FormatFloat(v, 'f', 4, 64)
}
