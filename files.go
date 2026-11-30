package archive

import (
	"errors"
	"fmt"
	"os"
)

// LoadFiles reads a media file and an RTP file from disk. This is the only
// file-reading path: inputs are local files whose format is exactly the
// subset this tool documents, and no external service is contacted.
func LoadFiles(mediaPath, rtpPath string) (Files, error) {
	media, err := readInput(mediaPath)
	if err != nil {
		return Files{}, fmt.Errorf("media input: %w", err)
	}
	rtp, err := readInput(rtpPath)
	if err != nil {
		return Files{}, fmt.Errorf("rtp input: %w", err)
	}
	f := Files{Media: media, RTP: rtp}
	if err := ValidateInputs(f); err != nil {
		return Files{}, err
	}
	return f, nil
}

func readInput(path string) ([]byte, error) {
	if path == "" {
		return nil, fmt.Errorf("%w: path is empty", ErrBadInput)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrBadInput, path)
	}
	if info.Size() > MaxInputBytes {
		return nil, fmt.Errorf("%w: %s is %d bytes, limit %d", ErrBadInput, path, info.Size(), MaxInputBytes)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, fmt.Errorf("%w: %s is empty", ErrBadInput, path)
	}
	return b, nil
}

// WriteFixtureFiles materializes a scenario's generated inputs so a user can
// inspect them, and returns their paths. It refuses to overwrite existing
// files unless the caller asks, because the fixtures are demo data.
func WriteFixtureFiles(dir string, seed int64, sc Scenario, overwrite bool) (mediaPath, rtpPath string, err error) {
	if dir == "" {
		return "", "", fmt.Errorf("%w: output directory is empty", ErrBadInput)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	f := ScenarioFiles(seed, sc)
	targets := []struct {
		name string
		data []byte
		path *string
	}{
		{"media.mkv", f.Media, &mediaPath},
		{"rtp.bin", f.RTP, &rtpPath},
	}
	for _, t := range targets {
		p := dir + string(os.PathSeparator) + t.name
		if !overwrite {
			if _, statErr := os.Stat(p); statErr == nil {
				return "", "", fmt.Errorf("%w: %s already exists", ErrBadInput, p)
			} else if !errors.Is(statErr, os.ErrNotExist) {
				return "", "", statErr
			}
		}
		if err := writeFileAtomic(p, t.data); err != nil {
			return "", "", err
		}
		*t.path = p
	}
	return mediaPath, rtpPath, nil
}
