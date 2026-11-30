package index

import "testing"

func TestDigestStability(t *testing.T) {
	a := ContentDigest([]byte("segment-bytes"))
	b := ContentDigest([]byte("segment-bytes"))
	c := ContentDigest([]byte("segment-bytes-2"))
	if a != b {
		t.Fatal("identical content must hash identically")
	}
	if a == c {
		t.Fatal("different content must hash differently")
	}
	if len(a.Hex()) != 64 {
		t.Fatalf("digest length = %d", len(a.Hex()))
	}
	e1 := EncapsulationDigest(EncapsulationProfile{Kind: "hls", Timescale: 1000, SampleCount: 3})
	e2 := EncapsulationDigest(EncapsulationProfile{Kind: "hls", Timescale: 1000, SampleCount: 3})
	e3 := EncapsulationDigest(EncapsulationProfile{Kind: "hls", Timescale: 90000, SampleCount: 3})
	if e1 != e2 || e1 == e3 {
		t.Fatal("encapsulation digest must follow profile, not payload")
	}
}

func TestParamSignatureCanonical(t *testing.T) {
	p1 := ParamSignature{"b": 2, "a": "x", "c": true}
	p2 := ParamSignature{"c": true, "a": "x", "b": 2}
	if p1.Canonical() != p2.Canonical() {
		t.Fatalf("map order changed signature: %s vs %s", p1.Canonical(), p2.Canonical())
	}
	p3 := ParamSignature{"b": 3, "a": "x", "c": true}
	if p1.Canonical() == p3.Canonical() {
		t.Fatal("value change did not alter signature")
	}
}

func TestTaskKeyDeterministic(t *testing.T) {
	in := SHA256Bytes([]byte("input"))
	params := ParamSignature{"target_bps": 800000}
	k1 := TaskKey(in, params)
	k2 := TaskKey(in, params)
	if k1 != k2 {
		t.Fatal("same input/params must produce same task key")
	}
	k3 := TaskKey(in, ParamSignature{"target_bps": 400000})
	if k1 == k3 {
		t.Fatal("parameter change did not change task key")
	}
	k4 := TaskKey(SHA256Bytes([]byte("other")), params)
	if k1 == k4 {
		t.Fatal("input change did not change task key")
	}
}
