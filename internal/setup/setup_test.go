package setup

import "testing"

func TestBuildTargetBackgroundLayer(t *testing.T) {
	tgt, err := BuildTarget(4, 4, "", "0,0,2,2", "#010203", "#0e90d2", 1, -1, -1)
	if err != nil {
		t.Fatal(err)
	}
	if tgt.Len() != 16 || tgt.PhaseEnd != 4 {
		t.Fatalf("len=%d phaseEnd=%d", tgt.Len(), tgt.PhaseEnd)
	}
	bg, err := ParseColor("#0e90d2")
	if err != nil {
		t.Fatal(err)
	}
	for p := tgt.PhaseEnd; p < tgt.Len(); p++ {
		if tgt.Colors[p] != bg {
			t.Fatalf("background pixel %d has colour %x", p, tgt.Colors[p])
		}
	}
}

func TestBuildTargetBackgroundDisabled(t *testing.T) {
	for _, raw := range []string{"", "none", "off"} {
		tgt, err := BuildTarget(4, 4, "", "0,0,2,2", "#010203", raw, 1, -1, -1)
		if err != nil {
			t.Fatal(err)
		}
		if tgt.Len() != 4 || tgt.PhaseEnd != 0 {
			t.Fatalf("%q: len=%d phaseEnd=%d", raw, tgt.Len(), tgt.PhaseEnd)
		}
	}
}
