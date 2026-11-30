package fixture

import (
	"testing"

	"mediatrace/internal/ingest"
)

func TestAllFixturesParseAndRecover(t *testing.T) {
	for _, name := range Names() {
		t.Run(name, func(t *testing.T) {
			b := Build(name)
			mxf, err := ingest.ParseMXF(b.MXF)
			if err != nil {
				t.Fatalf("mxf parse: %v", err)
			}
			mp4, err := ingest.ParseMP4(b.MP4)
			if err != nil {
				t.Fatalf("mp4 parse: %v", err)
			}
			ev, err := ingest.ParseEvents(b.Events)
			if err != nil {
				t.Fatalf("event parse: %v", err)
			}
			rtp, err := ingest.ParseRTP(b.RTP)
			if err != nil {
				t.Fatalf("rtp parse: %v", err)
			}
			if got := len(mxf.Items) + len(mp4.Items); got != b.WantItems {
				t.Fatalf("items = %d want %d", got, b.WantItems)
			}
			// 12 logical events plus 2 duplicate records = 14 raw records.
			if len(ev.Records) != b.WantItems+b.WantDupes {
				t.Fatalf("event records = %d want %d", len(ev.Records), b.WantItems+b.WantDupes)
			}
			// 11 unique packets: one sequence gap at item 5, no duplicates.
			if len(rtp.Records) != b.WantItems-1 {
				t.Fatalf("rtp records = %d want %d", len(rtp.Records), b.WantItems-1)
			}
			if b.DamageExpected {
				if len(mxf.Damage)+len(mp4.Damage)+len(ev.Damage)+len(rtp.Damage) == 0 {
					t.Fatal("damaged fixture must produce damage records")
				}
			}
		})
	}
}

func TestBoundaryColorConflict(t *testing.T) {
	b := Build("boundary")
	mxf, _ := ingest.ParseMXF(b.MXF)
	mp4, _ := ingest.ParseMP4(b.MP4)
	if len(mxf.Meta.Colors) != 1 || len(mp4.Meta.Colors) != 1 {
		t.Fatal("both sources must carry one color description")
	}
	if mxf.Meta.Colors[0].Primaries == mp4.Meta.Colors[0].Primaries {
		t.Fatal("boundary fixture requires disagreeing primaries")
	}
}

func TestNormalMetadataNormalized(t *testing.T) {
	b := Build("normal")
	mxf, _ := ingest.ParseMXF(b.MXF)
	mp4, _ := ingest.ParseMP4(b.MP4)
	if mxf.Meta.Transforms[0].Degrees != 90 {
		t.Fatalf("mxf rotation = %d", mxf.Meta.Transforms[0].Degrees)
	}
	if mxf.Meta.Crops[0].Width != 1280 || mxf.Meta.Crops[0].Height != 720 {
		t.Fatalf("mxf crop = %+v", mxf.Meta.Crops[0])
	}
	if mp4.Meta.Timescale != 90000 || mp4.Meta.Width != 1920 {
		t.Fatalf("mp4 meta = %+v", mp4.Meta)
	}
	// MXF and MP4 agree on color in the normal case.
	if mxf.Meta.Colors[0].Primaries != mp4.Meta.Colors[0].Primaries {
		t.Fatal("normal fixture must have consistent color")
	}
}

func TestFixturesAreDeterministic(t *testing.T) {
	for _, name := range Names() {
		a := Build(name)
		b := Build(name)
		if string(a.MXF) != string(b.MXF) || string(a.RTP) != string(b.RTP) {
			t.Fatalf("fixture %s not byte-stable", name)
		}
	}
}

func TestUnknownFixture(t *testing.T) {
	if Build("nope") != nil {
		t.Fatal("unknown fixture must return nil")
	}
}
