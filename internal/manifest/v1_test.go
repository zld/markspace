package manifest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"media-check/internal/fault"
)

const sampleV2 = `{
  "version": 2,
  "codec": "h264",
  "timescale": 90000,
  "profile": "main",
  "duration": 6000,
  "segments": [
    {"index": 0, "offset": 0, "size": 100, "duration": 3000, "timestamp": 0,
     "sha256": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "packets": 2}
  ],
  "keyframes": [
    {"unit_index": 1, "offset": 8, "size": 12, "timestamp": 0, "sha256": "bbbb"}
  ],
  "checks": {"container": "ok", "rtp": "ok"},
  "created": "2026-01-01T00:00:00Z",
  "notes": "fixture"
}`

func TestDecodeV2(t *testing.T) {
	m, err := Decode([]byte(sampleV2))
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != 2 || m.Codec != "h264" || m.Timescale != 90000 {
		t.Fatalf("%+v", m)
	}
	if len(m.Segments) != 1 || m.Segments[0].Packets != 2 {
		t.Fatalf("segments=%+v", m.Segments)
	}
	if m.Checks["rtp"] != "ok" {
		t.Fatalf("checks=%v", m.Checks)
	}
	if err := m.Valid(); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeV1(t *testing.T) {
	v1 := `{"version":1,"codec":"h265","timescale":90000,"segments":[],"keyframes":[]}`
	m, err := Decode([]byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != 1 {
		t.Fatalf("version=%d", m.Version)
	}
}

func TestUnknownRequiredFieldRejected(t *testing.T) {
	bad := `{"version":2,"codec":"av1","timescale":90000,"segments":[],"keyframes":[],"drm":"widevine"}`
	_, err := Decode([]byte(bad))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestUnknown {
		t.Fatalf("err=%v", err)
	}
	if !strings.Contains(fe.Detail, "drm") {
		t.Fatalf("detail=%q", fe.Detail)
	}
}

func TestUnknownFieldInOldVersionRejected(t *testing.T) {
	// "profile" is a v2 key, so a v1 manifest declaring it must be rejected.
	bad := `{"version":1,"codec":"av1","timescale":90000,"segments":[],"keyframes":[],"profile":"x"}`
	_, err := Decode([]byte(bad))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestUnknown {
		t.Fatalf("err=%v", err)
	}
}

func TestUnsupportedVersion(t *testing.T) {
	_, err := Decode([]byte(`{"version":7,"codec":"h264"}`))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestVersion {
		t.Fatalf("err=%v", err)
	}
}

func TestMissingVersion(t *testing.T) {
	_, err := Decode([]byte(`{"codec":"h264"}`))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestVersion {
		t.Fatalf("err=%v", err)
	}
}

func TestInvalidJSON(t *testing.T) {
	_, err := Decode([]byte(`{not json`))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestUnreadable {
		t.Fatalf("err=%v", err)
	}
}

func TestStringVersionRejected(t *testing.T) {
	_, err := Decode([]byte(`{"version":"2"}`))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestVersion {
		t.Fatalf("err=%v", err)
	}
}

func TestEncodeDeterministic(t *testing.T) {
	m, err := Decode([]byte(sampleV2))
	if err != nil {
		t.Fatal(err)
	}
	a, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Encode(m)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("encode is not deterministic")
	}
	round, err := Decode(a)
	if err != nil {
		t.Fatal(err)
	}
	if round.Codec != m.Codec || round.Timescale != m.Timescale ||
		len(round.Segments) != len(m.Segments) {
		t.Fatalf("round trip lost data: %+v", round)
	}
	// Encoding a v1 manifest always upgrades it to the current version.
	v1, _ := Decode([]byte(`{"version":1,"codec":"h264","timescale":90000,"segments":[],"keyframes":[]}`))
	out, err := Encode(v1)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["version"]) != "2" {
		t.Fatalf("encoded version=%s", raw["version"])
	}
}

func TestValidRejectsBadSegments(t *testing.T) {
	m := &Manifest{Timescale: 90000, Codec: "h264",
		Segments: []SegmentDoc{{Index: 0, Offset: 0, Size: 10, SHA256: strings.Repeat("a", 64)},
			{Index: 1, Offset: 5, Size: 10, SHA256: strings.Repeat("b", 64)}}}
	err := m.Valid()
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestInvalid {
		t.Fatalf("err=%v", err)
	}
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m.json")
	m, _ := Decode([]byte(sampleV2))
	if err := WriteFile(path, m, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Codec != "h264" {
		t.Fatalf("read back %+v", got)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("temp file left behind")
	}
}

func TestReadFileMissing(t *testing.T) {
	_, err := ReadFile(filepath.Join(t.TempDir(), "nope.json"))
	fe, _ := fault.From(err)
	if fe == nil || fe.Code != fault.CodeManifestUnreadable {
		t.Fatalf("err=%v", err)
	}
}
