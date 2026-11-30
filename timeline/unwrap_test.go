package timeline

import "testing"

func TestUnwrapperBasic(t *testing.T) {
	u, err := NewUnwrapper(8)
	if err != nil {
		t.Fatal(err)
	}
	seq := []uint64{253, 254, 255, 0, 1, 2}
	want := []int64{253, 254, 255, 256, 257, 258}
	for i, r := range seq {
		got, err := u.Next(r, "t", int64(i))
		if err != nil {
			t.Fatalf("sample %d: unexpected error %v", i, err)
		}
		if got != want[i] {
			t.Fatalf("sample %d: got %d want %d", i, got, want[i])
		}
	}
}

func TestUnwrapperBackwardAndNoWrap(t *testing.T) {
	u, _ := NewUnwrapper(16)
	feed := []uint64{1000, 1100, 1090}
	want := []int64{1000, 1100, 1090}
	for i, r := range feed {
		got, err := u.Next(r, "t", -1)
		if err != nil || got != want[i] {
			t.Fatalf("sample %d: got %d err %v", i, got, err)
		}
	}
}

func TestUnwrapper32BitWrap(t *testing.T) {
	u, _ := NewUnwrapper(32)
	vals := []uint64{0xFFFFFFF0, 0xFFFFFFF8, 0x00000004, 0x00000010}
	want := []int64{0xFFFFFFF0, 0xFFFFFFF8, 0x100000004, 0x100000010}
	for i, r := range vals {
		got, err := u.Next(r, "rtp", int64(i*12))
		if err != nil || got != want[i] {
			t.Fatalf("sample %d: got %#x want %#x err %v", i, got, want[i], err)
		}
	}
}

func TestUnwrapperAmbiguousHalfRange(t *testing.T) {
	u, _ := NewUnwrapper(8)
	if _, err := u.Next(0, "t", 0); err != nil {
		t.Fatal(err)
	}
	// 128 is exactly half a modulus away from 0: ambiguous.
	_, err := u.Next(128, "t", 7)
	if err == nil {
		t.Fatal("expected ambiguity error")
	}
	me, ok := err.(*MediaError)
	if !ok || !me.Recoverable || me.ByteOffset != 7 || me.Op != "unwrap" {
		t.Fatalf("error shape wrong: %v", err)
	}
	// State must be untouched: the next unambiguous sample re-anchors.
	got, err := u.Next(5, "t", 9)
	if err != nil || got != 5 {
		t.Fatalf("recovery failed: got %d err %v", got, err)
	}
}

func TestUnwrapperRejectsBadWidth(t *testing.T) {
	if _, err := NewUnwrapper(0); err == nil {
		t.Fatal("expected error for 0 bits")
	}
	if _, err := NewUnwrapper(64); err == nil {
		t.Fatal("expected error for 64 bits")
	}
}
