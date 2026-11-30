package clock

import "testing"

func TestNewReduces(t *testing.T) {
	r := New(6, 8)
	if r.Num() != 3 || r.Den() != 4 {
		t.Fatalf("got %d/%d", r.Num(), r.Den())
	}
	if New(0, 7).String() != "0" {
		t.Fatal("zero should normalize to 0/1")
	}
}

func TestAddSubExact(t *testing.T) {
	// 1/3 + 1/6 = 1/2, no float rounding anywhere
	if got := New(1, 3).Add(New(1, 6)); got.Cmp(New(1, 2)) != 0 {
		t.Fatalf("1/3+1/6 = %s", got)
	}
	if got := New(1, 2).Sub(New(1, 3)); got.Cmp(New(1, 6)) != 0 {
		t.Fatalf("1/2-1/3 = %s", got)
	}
}

func TestCmpAndFloor(t *testing.T) {
	if New(2, 3).Cmp(New(3, 4)) >= 0 {
		t.Fatal("2/3 < 3/4")
	}
	if New(-7, 2).Floor() != -4 {
		t.Fatalf("floor(-7/2) = %d", New(-7, 2).Floor())
	}
	if New(7, 2).Floor() != 3 {
		t.Fatalf("floor(7/2) = %d", New(7, 2).Floor())
	}
}

func TestMulInt(t *testing.T) {
	if got := New(3, 4).MulInt(8); got.Cmp(New(6, 1)) != 0 {
		t.Fatalf("3/4*8 = %s", got)
	}
}

func TestString(t *testing.T) {
	if New(5, 1).String() != "5" || New(5, 3).String() != "5/3" {
		t.Fatal("unexpected string form")
	}
}

func TestPanicOnBadDen(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic for den <= 0")
		}
	}()
	New(1, 0)
}
