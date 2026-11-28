package residentset

import "testing"

// TestFreeIsWhatAdmitMeasuresACandidateAgainst guards the fit meter: Free is the
// envelope less headroom less what is resident, so a candidate fits exactly when its
// bytes are within Free, and it never wraps when headroom or the set exceed the envelope.
func TestFreeIsWhatAdmitMeasuresACandidateAgainst(t *testing.T) {
	s := Set{
		Envelope: 100 << 30,
		Slots:    []Slot{slot("m1", 4096, 8001, "u1", true, 30<<30, 1), slot("m2", 4096, 8002, "u2", false, 20<<30, 2)},
	}
	p := Policy{HeadroomBytes: 10 << 30}
	free := Free(s, p)
	if free != 40<<30 {
		t.Fatalf("Free = %d GiB, want 40", free>>30)
	}
	for _, tc := range []struct {
		bytes uint64
		fits  bool
	}{{free, true}, {free + 1, false}} {
		_, refusal := Admit(s, slot("c", 4096, 8003, "u3", false, tc.bytes, 3), p)
		if (refusal == Refusal{}) != tc.fits {
			t.Errorf("candidate of %d bytes beside Free %d: refusal %+v, want fits=%v", tc.bytes, free, refusal, tc.fits)
		}
	}
	if got := Free(Set{Envelope: 10, Slots: []Slot{{Bytes: 50}}}, Policy{HeadroomBytes: 100}); got != 0 {
		t.Errorf("an over-committed set has Free %d, want 0", got)
	}
}
