package timeline

import "testing"

func TestNewRateRejectsZero(t *testing.T) {
	if _, err := NewRate(0, 1); err == nil {
		t.Fatal("expected error for zero numerator")
	}
	if _, err := NewRate(1, 0); err == nil {
		t.Fatal("expected error for zero denominator")
	}
}

func TestRateNormalize(t *testing.T) {
	got := Rate{Num: 30000, Den: 1000}.Normalize()
	want := Rate{Num: 30, Den: 1}
	if got != want {
		t.Fatalf("normalized rate = %v, want %v", got, want)
	}
}

func TestTicksExactConversions(t *testing.T) {
	cases := []struct {
		name string
		in   Ticks
		dst  Rate
		want int64
	}{
		{"video 30k->90k", Ticks{30000, Rate{30000, 1}}, CommonTimeBase, 90000},
		{"audio 48k->90k", Ticks{48000, Rate{48000, 1}}, CommonTimeBase, 90000},
		{"meta 1k->90k", Ticks{1, Rate{1000, 1}}, CommonTimeBase, 90},
		{"90k->30k", Ticks{90000, CommonTimeBase}, Rate{30000, 1}, 30000},
		{"90k->48k", Ticks{90000, CommonTimeBase}, Rate{48000, 1}, 48000},
		{"identity", Ticks{42, Rate{90000, 1}}, Rate{90000, 1}, 42},
	}
	for _, c := range cases {
		got, err := c.in.To(c.dst)
		if err != nil {
			t.Fatalf("%s: unexpected error %v", c.name, err)
		}
		if got.Value != c.want {
			t.Fatalf("%s: got %d, want %d", c.name, got.Value, c.want)
		}
	}
}

func TestTicksInexactConversionRejected(t *testing.T) {
	// 91 ticks at 90k cannot be represented exactly at 48k.
	in := Ticks{Value: 91, TimeBase: CommonTimeBase}
	if _, err := in.To(Rate{48000, 1}); err == nil {
		t.Fatal("expected inexact conversion error")
	}
}

func TestCmpAndAbsDelta(t *testing.T) {
	a := Ticks{Value: 30000, TimeBase: Rate{30000, 1}}
	b := Ticks{Value: 48000, TimeBase: Rate{48000, 1}}
	c, err := Cmp(a, b)
	if err != nil || c != 0 {
		t.Fatalf("Cmp equal instants = %d, %v", c, err)
	}
	d, err := AbsDelta(a, Ticks{Value: 90001, TimeBase: CommonTimeBase})
	if err != nil || d != 1 {
		t.Fatalf("AbsDelta = %d, %v; want 1 tick", d, err)
	}
}

func TestMediaErrorShape(t *testing.T) {
	e := NewError("video-hi", StageParse, "box", 128, true, "bad box")
	if e.Track != "video-hi" || e.Stage != StageParse || e.ByteOffset != 128 || !e.Recoverable {
		t.Fatalf("structured error lost fields: %+v", e)
	}
	bag := &ErrorBag{}
	bag.Add(e)
	bag.Add(NewError("x", StageTransform, "drift", 5, false, "fatal"))
	if bag.Count() != 2 || bag.RecoverableCount() != 1 || bag.FatalCount() != 1 {
		t.Fatalf("bag counts wrong: %+v", bag)
	}
}
