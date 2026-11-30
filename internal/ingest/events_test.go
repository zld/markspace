package ingest

import "testing"

func TestParseEventsHappyPath(t *testing.T) {
	stream := WriteEventStream(
		WriteEvent(1, 100, 1000, 1),
		WriteEvent(2, 100, 1100, 2),
		WriteEvent(3, 101, 1200, 1),
	)
	res, err := ParseEvents(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Damage) != 0 || len(res.Records) != 3 {
		t.Fatalf("records=%d damage=%v", len(res.Records), res.Damage)
	}
	if res.Records[0].Offset != 4 || res.Records[1].Seq != 2 {
		t.Fatalf("offset/seq not retained: %+v", res.Records)
	}
}

func TestParseEventsBadMagicAndTruncation(t *testing.T) {
	if _, err := ParseEvents([]byte("XXXX")); err == nil {
		t.Fatal("bad magic must error")
	}
	res, err := ParseEvents(append(EventMagic[:], WriteEvent(1, 1, 10, 1)[:7]...))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 0 || len(res.Damage) != 1 || res.Damage[0].Code != CodeTruncated {
		t.Fatalf("want truncation, got rec=%d dmg=%v", len(res.Records), res.Damage)
	}
}

func TestParseEventsCorruptRecordResyncs(t *testing.T) {
	good1 := WriteEvent(1, 100, 1000, 1)
	good2 := WriteEvent(2, 101, 1100, 1)
	bad := make([]byte, eventRecordSize)
	// kind out of range and nonzero reserved bytes => undecodable
	bad[16] = 99
	bad[17] = 1
	stream := WriteEventStream(good1, bad, good2)
	res, err := ParseEvents(stream)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Records) != 2 || res.Records[1].Seq != 2 {
		t.Fatalf("resync failed: rec=%+v dmg=%v", res.Records, res.Damage)
	}
	if len(res.Damage) != 1 || res.Damage[0].Code != CodeBadEvent {
		t.Fatalf("want one bad-event damage, got %v", res.Damage)
	}
	if res.Damage[0].Offset != 4+int64(eventRecordSize) {
		t.Fatalf("damage offset = %d", res.Damage[0].Offset)
	}
}
