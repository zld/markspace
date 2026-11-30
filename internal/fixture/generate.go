package fixture

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Names of the deterministic artifacts.
const (
	GoodFile      = "good.mov"
	TruncatedFile = "truncated.mov"
	BadTableFile  = "badtable.mov"
	MapFile       = "map.json"
)

// SamplesPerTrack is the fixed number of samples on each generated track.
const SamplesPerTrack = 4

// MapRule is one explicit source->target track mapping as stored in map.json.
type MapRule struct {
	SourceTrackID uint32 `json:"source_track_id"`
	TargetTrackID uint32 `json:"target_track_id"`
	MediaType     string `json:"media_type"`
	Codec         string `json:"codec"`
}

// MapFileSpec is the on-disk mapping document consumed by the remux command.
type MapFileSpec struct {
	TargetTimescale uint32    `json:"target_timescale"`
	Rules           []MapRule `json:"rules"`
}

// spec describes one generated track.
type spec struct {
	trackID   uint32
	media     string
	codec     string
	timescale uint32
	payloads  [][]byte
	dts       []int64
	dur       []uint64
	ctts      []int64 // composition offsets; video uses negative values
	sync      []bool
}

// deterministicSample produces stable compressed-looking payload bytes
// without performing any real encoding.
func deterministicSample(media string, trackID uint32, idx int, size int) []byte {
	b := make([]byte, size)
	for i := range b {
		h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d:%d", media, trackID, idx, i)))
		b[i] = h[i%sha256.Size]
	}
	return b
}

func buildSpecs() []spec {
	video := spec{
		trackID: 1, media: "vide", codec: "avc1", timescale: 90000,
		dts:  []int64{0, 3000, 6000, 9000},
		dur:  []uint64{3000, 3000, 3000, 3000},
		ctts: []int64{0, -1000, 1000, 0}, // negative composition offset
		sync: []bool{true, false, false, true},
	}
	for i := 0; i < SamplesPerTrack; i++ {
		video.payloads = append(video.payloads, deterministicSample("vide", 1, i, 40+i*4))
	}
	audio := spec{
		trackID: 2, media: "soun", codec: "mp4a", timescale: 48000,
		dts:  []int64{0, 1024, 2048, 3072},
		dur:  []uint64{1024, 1024, 1024, 1024},
		ctts: []int64{0, 0, 0, 0},
		sync: []bool{true, true, true, true},
	}
	for i := 0; i < SamplesPerTrack; i++ {
		audio.payloads = append(audio.payloads, deterministicSample("soun", 2, i, 24+i*2))
	}
	return []spec{video, audio}
}

// Generate writes all deterministic artifacts into dir and returns the
// mapping document plus the absolute file paths.
func Generate(dir string) (MapFileSpec, map[string]string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return MapFileSpec{}, nil, err
	}
	specs := buildSpecs()
	goodPath := filepath.Join(dir, GoodFile)
	if err := writeGood(goodPath, specs, true); err != nil {
		return MapFileSpec{}, nil, err
	}
	full, err := os.ReadFile(goodPath)
	if err != nil {
		return MapFileSpec{}, nil, err
	}
	// truncated.mov: the last top-level box (moov) declares a size that runs
	// past EOF. The header itself is intact, so the fault offset points at the
	// exact box whose size is dishonest rather than at a partial header.
	if err := truncateLastBox(filepath.Join(dir, TruncatedFile), full); err != nil {
		return MapFileSpec{}, nil, err
	}
	// badtable.mov: structurally valid but the stco offset points outside mdat.
	if err := writeGood(filepath.Join(dir, BadTableFile), specs, false); err != nil {
		return MapFileSpec{}, nil, err
	}
	if err := corruptOneOffset(filepath.Join(dir, BadTableFile)); err != nil {
		return MapFileSpec{}, nil, err
	}
	mf := MapFileSpec{
		TargetTimescale: 90000,
		Rules: []MapRule{
			{SourceTrackID: 1, TargetTrackID: 101, MediaType: "vide", Codec: "avc1"},
			{SourceTrackID: 2, TargetTrackID: 102, MediaType: "soun", Codec: "mp4a"},
		},
	}
	paths := map[string]string{
		GoodFile:      goodPath,
		TruncatedFile: filepath.Join(dir, TruncatedFile),
		BadTableFile:  filepath.Join(dir, BadTableFile),
		MapFile:       filepath.Join(dir, MapFile),
	}
	doc, err := json.MarshalIndent(mf, "", "  ")
	if err != nil {
		return MapFileSpec{}, nil, err
	}
	if err := os.WriteFile(paths[MapFile], append(doc, '\n'), 0o644); err != nil {
		return MapFileSpec{}, nil, err
	}
	return mf, paths, nil
}
