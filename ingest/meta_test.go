package ingest

import (
	"testing"

	"streamcheck/fixture"
	"streamcheck/timeline"
)

func TestParseMetaAllKinds(t *testing.T) {
	recs := []fixture.MetaRecord{
		{Tag: fixture.TagSubtitle, ID: "sub", StartTime: 500, EndTime: 2500, Payload: []byte("cap")},
		{Tag: fixture.TagChapter, ID: "ch", StartTime: 0, EndTime: 0, Payload: []byte("chap")},
		{Tag: fixture.TagID3, ID: "id3", StartTime: 1500, EndTime: 0, Payload: fixture.BuildID3("x")},
		{Tag: fixture.TagSEI, ID: "sei", StartTime: 3000, EndTime: 0, Payload: []byte{0, 1}},
	}
	data := fixture.EncodeMeta(recs)
	bag := &timeline.ErrorBag{}
	events := ParseMeta(MetaSource{
		Track: "v", Data: data, TimeBase: timeline.Rate{Num: 1000, Den: 1},
	}, bag)
	if bag.Count() != 0 {
		t.Fatalf("clean sidecar produced errors: %d", bag.Count())
	}
	if len(events) != 4 {
		t.Fatalf("events=%d, want 4", len(events))
	}
	want := map[string]bool{
		timeline.KindSubtitle: false, timeline.KindChapter: false,
		timeline.KindID3: false, timeline.KindSEI: false,
	}
	for _, e := range events {
		want[e.Kind] = true
		if e.RawOffset < 0 {
			t.Fatal("event missing source offset")
		}
	}
	for k, seen := range want {
		if !seen {
			t.Fatalf("missing event kind %s", k)
		}
	}
}

func TestParseMetaTruncatedRecord(t *testing.T) {
	recs := []fixture.MetaRecord{
		{Tag: fixture.TagChapter, ID: "ch", StartTime: 0, EndTime: 0, Payload: []byte("ok")},
	}
	data := fixture.EncodeMeta(recs)
	// Cut the sidecar mid-record: scanning must report a recoverable error.
	truncated := data[:len(data)-3]
	bag := &timeline.ErrorBag{}
	events := ParseMeta(MetaSource{
		Track: "v", Data: truncated, TimeBase: timeline.Rate{Num: 1000, Den: 1},
	}, bag)
	if bag.RecoverableCount() == 0 {
		t.Fatal("truncated sidecar did not produce a recoverable error")
	}
	// Earlier complete records remain available.
	if len(events) > 1 {
		t.Fatalf("recovered events=%d, expected at most the prefix", len(events))
	}
}

func TestParseMetaBadID3Sync(t *testing.T) {
	recs := []fixture.MetaRecord{
		{Tag: fixture.TagID3, ID: "id3", StartTime: 1, EndTime: 0, Payload: []byte("no-sync")},
	}
	data := fixture.EncodeMeta(recs)
	bag := &timeline.ErrorBag{}
	events := ParseMeta(MetaSource{
		Track: "v", Data: data, TimeBase: timeline.Rate{Num: 1000, Den: 1},
	}, bag)
	if len(events) != 0 || bag.Count() == 0 {
		t.Fatal("ID3 without sync tag must be rejected")
	}
}
