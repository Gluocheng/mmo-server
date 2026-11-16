package admit

import "testing"

func TestAcquireSpreadsThenBusy(t *testing.T) {
	g := New(2)
	got := map[int]int{}
	for i := 0; i < 4; i++ {
		id, ok := g.AcquireFrom(0)
		if !ok {
			t.Fatalf("acquire %d", i)
		}
		got[id]++
	}
	if got[0] == 0 || got[1] == 0 {
		t.Fatalf("not spread: %v", got)
	}
	for {
		if _, ok := g.AcquireFrom(0); !ok {
			break
		}
	}
	if _, ok := g.AcquireFrom(0); ok {
		t.Fatal("expected busy")
	}
	g.Release(0)
	id, ok := g.AcquireFrom(0)
	if !ok || id != 0 {
		t.Fatalf("after release: id=%d ok=%v", id, ok)
	}
	g.Release(0)
	g.Release(0)
	if g.Pending(0) < 0 {
		t.Fatal("pending below zero")
	}
}
