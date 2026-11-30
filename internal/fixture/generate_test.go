package fixture

import (
	"bytes"
	"testing"

	"medialint/internal/scan"
)

func TestGenerateIsDeterministic(t *testing.T) {
	a, err := Generate(7)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Generate(7)
	if err != nil {
		t.Fatal(err)
	}
	if len(a) != len(b) {
		t.Fatalf("case count %d vs %d", len(a), len(b))
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			t.Fatalf("case %d name differs", i)
		}
		if !bytes.Equal(a[i].Video, b[i].Video) {
			t.Fatalf("case %s video differs", a[i].Name)
		}
	}
}

func TestSeedChangesStreams(t *testing.T) {
	a, _ := Generate(7)
	b, _ := Generate(8)
	if bytes.Equal(a[0].Video, b[0].Video) {
		t.Fatal("seeds should produce different streams")
	}
}

func TestNormalCaseIsConsistent(t *testing.T) {
	cases, err := Generate(7)
	if err != nil {
		t.Fatal(err)
	}
	normal := cases[0]
	sc := scan.Scan(normal.Video, scan.Config{Codec: normal.Codec})
	if len(sc.Findings) != 0 {
		t.Fatalf("normal sample has scan findings: %v", sc.Findings)
	}
	if sc.Frames == 0 || sc.Keyframes == 0 {
		t.Fatalf("normal sample has no frames: frames=%d keys=%d", sc.Frames, sc.Keyframes)
	}
	if len(normal.Index.Entries) != sc.Frames {
		t.Fatalf("index entries=%d frames=%d", len(normal.Index.Entries), sc.Frames)
	}
}

func TestTruncatedCaseLosesTail(t *testing.T) {
	cases, _ := Generate(7)
	base := cases[0].Video
	trunc := cases[1].Video
	if len(trunc) >= len(base) {
		t.Fatal("truncated sample should be shorter")
	}
	sc := scan.Scan(trunc, scan.Config{Codec: scan.CodecH264})
	found := false
	for _, e := range sc.Findings {
		if e.Code == "SCAN_TRUNCATED_UNIT" {
			found = true
		}
	}
	if !found {
		t.Fatalf("truncated sample did not report truncation: %v", sc.Findings)
	}
}

func TestConfigRecordParses(t *testing.T) {
	if err := ConfigRecordMarshal(); err != nil {
		t.Fatal(err)
	}
}
