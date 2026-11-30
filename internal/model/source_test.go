package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

func TestHashFileBasicAndLimit(t *testing.T) {
	data := bytes.Repeat([]byte("abc"), 100)
	want := sha256.Sum256(data)
	got, n, err := HashFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if n != int64(len(data)) || got != hex.EncodeToString(want[:]) {
		t.Fatalf("hash mismatch n=%d got=%s", n, got)
	}
	big := bytes.NewReader(make([]byte, MaxFileSize+1))
	_, _, err = HashFile(big)
	if AsFault(err) == nil || AsFault(err).Code != CodeFileTooLarge {
		t.Fatalf("expected file-too-large, got %v", err)
	}
}

func sampleTrack(id uint32) *Track {
	return &Track{
		TrackID:   id,
		MediaType: MediaVideo,
		Timescale: 90000,
		Codec:     CodecConfig{Codec: CodecAVC1, ConfigType: "avcC", ConfigBytes: []byte{1, 2, 3}},
		Samples: []Sample{
			{Index: 0, DTS: 0, PTSOffset: 0, Duration: 3000, DataOffset: 32, Size: 10, PayloadSHA256: "aa", IsSync: true},
			{Index: 1, DTS: 3000, PTSOffset: -100, Duration: 3000, DataOffset: 42, Size: 12, PayloadSHA256: "bb", IsSync: false},
		},
	}
}

func TestBuildTrackDigestDeterministic(t *testing.T) {
	d1 := BuildTrackDigest(sampleTrack(1))
	d2 := BuildTrackDigest(sampleTrack(1))
	if d1 != d2 || len(d1) != 64 {
		t.Fatalf("digest not deterministic: %q %q", d1, d2)
	}
	changed := sampleTrack(1)
	changed.Samples[1].PTSOffset = -50
	if BuildTrackDigest(changed) == d1 {
		t.Fatal("changing a sample descriptor must change the digest")
	}
	other := sampleTrack(2)
	if BuildTrackDigest(other) == d1 {
		t.Fatal("changing track id must change the digest")
	}
}

func TestDerivedKeyDeterminismAndSensitivity(t *testing.T) {
	tracks := []*Track{sampleTrack(1)}
	src := BuildSourceSummary("deadbeef", 123, tracks)
	type mapRule struct {
		From uint32 `json:"from"`
		To   uint32 `json:"to"`
	}
	mapping := []mapRule{{1, 10}}
	cfg := struct {
		Timescale uint32 `json:"timescale"`
	}{48000}

	k1 := DerivedKey(src, mapping, cfg)
	k2 := DerivedKey(src, mapping, cfg)
	if k1 != k2 || len(k1) != 64 {
		t.Fatal("derived key must be deterministic hex sha256")
	}
	if DerivedKey(BuildSourceSummary("cafebabe", 123, tracks), mapping, cfg) == k1 {
		t.Fatal("source digest change must invalidate key")
	}
	if DerivedKey(src, []mapRule{{1, 11}}, cfg) == k1 {
		t.Fatal("mapping change must invalidate key")
	}
	if DerivedKey(src, mapping, struct {
		Timescale uint32 `json:"timescale"`
	}{24000}) == k1 {
		t.Fatal("output config change must invalidate key")
	}
}

func TestBuildSourceSummary(t *testing.T) {
	src := BuildSourceSummary("abc", 9, []*Track{sampleTrack(1), sampleTrack(2)})
	if len(src.Tracks) != 2 || src.Tracks[0].Samples != 2 || len(src.Tracks[0].Digest) != 64 {
		t.Fatalf("bad summary: %+v", src)
	}
	if src.Tracks[1].Digest == src.Tracks[0].Digest {
		t.Fatal("distinct tracks must have distinct digests")
	}
}
