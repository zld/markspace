package pipeline

import (
	"os"
	"path/filepath"

	"mediacross/internal/fixture"
)

// FixtureSet is the on-disk form of one case's generated inputs. Everything is
// written by this process; no external media is read.
type FixtureSet struct {
	Dir    string
	Files  map[string]string // source id -> path
	Output string
	// Manifest is the case's declarative description.
	Manifest *Manifest
}

// WriteFixtures writes data to dir under name and returns its path.
func WriteFixtures(dir, name string, data []byte) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return path, nil
}

// NormalManifest describes the healthy three-track remux.
func NormalManifest() *Manifest {
	return &Manifest{
		Case:    "normal",
		Sources: []SourceDecl{{ID: "cam-a", Format: "mp4", Node: "node-a"}},
		Tracks: []TrackDecl{
			{Source: "cam-a", TrackID: 1, TargetID: 1, Kind: "video", Codec: "avc1", Order: 0},
			{Source: "cam-a", TrackID: 2, TargetID: 2, Kind: "audio", Codec: "mp4a", Order: 0},
			{Source: "cam-a", TrackID: 3, TargetID: 3, Kind: "video", Codec: "hvc1", Order: 0},
		},
	}
}

// DamagedManifest describes a case whose MP4 is truncated.
func DamagedManifest() *Manifest {
	m := NormalManifest()
	m.Case = "damaged"
	return m
}

// BoundaryManifest joins an MP4 source and an RTP source whose 32-bit
// timestamps wrap, with an explicit switch marker on a video target. The two
// tracks share the hvc1 codec so they can form a single output track.
func BoundaryManifest() *Manifest {
	return &Manifest{
		Case: "boundary",
		Sources: []SourceDecl{
			{ID: "cam-a", Format: "mp4", Node: "node-a"},
			{ID: "cam-b", Format: "rtp+ts", Node: "node-b"},
		},
		Tracks: []TrackDecl{
			{Source: "cam-a", TrackID: 3, TargetID: 1, Kind: "video", Codec: "hvc1", Order: 0},
			{Source: "cam-b", TrackID: fixture.RTPSSRC, TargetID: 1, Kind: "video", Codec: "hvc1", Order: 1},
		},
		Switches: []SwitchDecl{
			{Target: 1, Source: "cam-b", TrackID: fixture.RTPSSRC, Continue: true},
		},
	}
}

// RecoverManifest describes a two-source job whose first attempt fails because
// a declared track is missing from its source.
func RecoverManifest() *Manifest {
	m := BoundaryManifest()
	m.Case = "recover"
	return m
}

// WriteMP4 writes data as name in dir.
func WriteMP4(dir, name string, data []byte) (string, error) {
	return WriteFixtures(dir, name, data)
}

// WriteStreamFixtures writes the MPEG-TS and RTP fixtures used by the
// timestamp cases and returns their paths keyed by source id.
func WriteStreamFixtures(dir string) (map[string]string, error) {
	out := map[string]string{}
	p, err := WriteFixtures(dir, "stream.ts", fixture.TSNormal())
	if err != nil {
		return nil, err
	}
	out["ts"] = p
	p, err = WriteFixtures(dir, "wrapped.rtp", fixture.RTPWrapped())
	if err != nil {
		return nil, err
	}
	out["rtp"] = p
	return out, nil
}
