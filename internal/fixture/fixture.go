// Package fixture generates the full local sample set used by tests and
// the archive-lab "fixture" command. All media is synthetic: structurally
// valid fMP4 boxes produced with an explicit deterministic byte payload,
// so no external media file or decoder is required.
package fixture

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Scenario directory names generated under the fixture root.
const (
	DirNormal    = "normal"
	DirReplace   = "replace"
	DirMetadata  = "metadata"
	DirUnchanged = "unchanged"
	DirTruncated = "truncated"
	DirMalformed = "malformed"

	// PlaylistName is identical across recovery stages so runs target the
	// same path and only the content digest changes.
	PlaylistName = "case.m3u8"
	// MalformedManifestName is the damaged DASH manifest path.
	MalformedManifestName = "case.mpd"

	segmentPayloadBytes = 1000
	segmentCount        = 3
)

// SampleCountForTest exposes the synthetic mdat sample count so planners in
// other packages size their profiles consistently with the fixtures.
func SampleCountForTest() int { return segmentPayloadBytes }

// box emits a minimal ISOBMFF box.
func box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out, uint32(8+len(payload)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

// m4s builds a structurally valid fMP4 fragment with deterministic samples.
func m4s(seed, variant byte) []byte {
	ftypPayload := append([]byte("iso5"),
		0, 0, 2, 0, 'i', 's', 'o', '5', 'd', 'a', 's', 'h')
	mfhd := box("mfhd", []byte{0, 0, 0, 0, 0, 0, 0, 1})
	samples := make([]byte, segmentPayloadBytes)
	for i := range samples {
		samples[i] = byte(int(seed)*31 + i*7 + int(variant)*13)
	}
	var data []byte
	data = append(data, box("ftyp", ftypPayload)...)
	data = append(data, box("moof", mfhd)...)
	data = append(data, box("mdat", samples)...)
	return data
}

func hlsPlaylist(metaTag string) string {
	body := "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n"
	body += "#EXT-X-MAP:URI=\"init.mp4\"\n"
	for s := 0; s < segmentCount; s++ {
		body += fmt.Sprintf("#EXTINF:4.0,\nseg%d.m4s\n", s)
	}
	body += "#EXT-X-ENDLIST\n"
	if metaTag != "" {
		body += "# " + metaTag + "\n"
	}
	return body
}

// stage describes one recovery-stage directory.
type stage struct {
	dir      string
	variant  byte
	tag      string
	truncate bool
}

// Generate writes every scenario under root and returns the scenario roots.
func Generate(root string) (map[string]string, error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	stages := []stage{
		{DirNormal, 1, "normal", false},
		{DirReplace, 2, "normal", false}, // same manifest, new segment bytes
		{DirMetadata, 3, "metadata-v2", false},
		{DirUnchanged, 1, "normal", false}, // byte-identical to normal
		{DirTruncated, 1, "normal", true},
	}
	roots := map[string]string{}
	for _, st := range stages {
		dir := filepath.Join(root, st.dir)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		roots[st.dir] = dir
		if err := writeStage(dir, st); err != nil {
			return nil, err
		}
	}

	// Damaged DASH manifest in its own directory.
	mdir := filepath.Join(root, DirMalformed)
	if err := os.MkdirAll(mdir, 0o755); err != nil {
		return nil, err
	}
	roots[DirMalformed] = mdir
	if err := os.WriteFile(filepath.Join(mdir, MalformedManifestName),
		[]byte(`<?xml version="1.0"?><MPD><Period><AdaptationSet>`), 0o644); err != nil {
		return nil, err
	}

	// Top-level acceptance files. The normal HLS/DASH inputs and the damaged
	// inputs are reachable by the exact command line paths in the spec.
	if err := writeTopLevelCases(root); err != nil {
		return nil, err
	}
	return roots, nil
}

// writeTopLevelCases emits the flat, spec-named fixtures at the fixture
// root. The recovery stages remain available in their subdirectories.
func writeTopLevelCases(root string) error {
	top := []struct {
		manifest string
		variant  byte
		tag      string
		truncate bool
	}{
		{"normal.m3u8", 1, "normal", false},
		{"replace.m3u8", 2, "normal", false},
		{"metadata.m3u8", 3, "metadata-v2", false},
		{"unchanged.m3u8", 1, "normal", false},
		{"truncated.m3u8", 1, "normal", true},
	}
	// One shared init segment plus prefixed segment files per scenario so
	// the flat directory never has colliding segment names.
	initData := append(box("ftyp", []byte("iso5dash")),
		box("moov", box("mvhd", make([]byte, 100)))...)
	if err := os.WriteFile(filepath.Join(root, "init.mp4"), initData, 0o644); err != nil {
		return err
	}
	for _, c := range top {
		prefix := strings.TrimSuffix(c.manifest, ".m3u8")
		var body strings.Builder
		body.WriteString("#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:4\n")
		body.WriteString("#EXT-X-MAP:URI=\"init.mp4\"\n")
		// The unchanged case is byte-identical to normal: same manifest
		// text and the same referenced segment files, so its content-
		// addressed index and cache entry are reused rather than rebuilt.
		segPrefix := prefix
		if prefix == "unchanged" {
			segPrefix = "normal"
		}
		for s := 0; s < segmentCount; s++ {
			name := fmt.Sprintf("%s.seg%d.m4s", segPrefix, s)
			if prefix != "unchanged" {
				data := m4s(byte(s+1), c.variant)
				if c.truncate && s == 1 {
					data = data[:len(data)-40]
				}
				if err := os.WriteFile(filepath.Join(root, name), data, 0o644); err != nil {
					return err
				}
			}
			body.WriteString(fmt.Sprintf("#EXTINF:4.0,\n%s\n", name))
		}
		if prefix != "unchanged" {
			body.WriteString("#EXT-X-ENDLIST\n# " + c.tag + "\n")
		} else {
			body.WriteString("#EXT-X-ENDLIST\n# normal\n")
		}
		if err := os.WriteFile(filepath.Join(root, c.manifest),
			[]byte(body.String()), 0o644); err != nil {
			return err
		}
	}
	// DASH: one valid MPD and one malformed MPD at the top level.
	if err := os.WriteFile(filepath.Join(root, "normal.mpd"),
		[]byte(validTopLevelMPD()), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(root, "malformed.mpd"),
		[]byte(`<?xml version="1.0"?><MPD><Period><AdaptationSet>`), 0o644); err != nil {
		return err
	}
	return nil
}

func validTopLevelMPD() string {
	return `<?xml version="1.0"?>
<MPD type="static" mediaPresentationDuration="PT12S">
  <Period duration="PT12S">
    <AdaptationSet mimeType="video/mp4" codecs="avc1.4d401f">
      <SegmentTemplate timescale="1000" media="normal.seg$Number$.m4s"
        initialization="init.mp4" startNumber="0">
        <SegmentTimeline>
          <S t="0" d="4000"/><S d="4000"/><S d="4000"/>
        </SegmentTimeline>
      </SegmentTemplate>
      <Representation id="v0" bandwidth="800000"/>
    </AdaptationSet>
  </Period>
</MPD>`
}

func writeStage(dir string, st stage) error {
	initData := append(box("ftyp", []byte("iso5dash")),
		box("moov", box("mvhd", make([]byte, 100)))...)
	if err := os.WriteFile(filepath.Join(dir, "init.mp4"), initData, 0o644); err != nil {
		return err
	}
	for s := 0; s < segmentCount; s++ {
		data := m4s(byte(s+1), st.variant)
		if st.truncate && s == 1 {
			data = data[:len(data)-40] // damage the middle segment
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("seg%d.m4s", s)), data, 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, PlaylistName),
		[]byte(hlsPlaylist(st.tag)), 0o644)
}
