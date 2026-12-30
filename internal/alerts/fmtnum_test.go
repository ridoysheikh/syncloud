package alerts

import "testing"

// A rate that is 100% in all but the last bit reads as 100.
func TestNumbersInMessages(t *testing.T) {
	for v, want := range map[float64]string{99.99999999999999: "100", 100: "100", 12: "12", 0.5: "0.50", 3.14159: "3.14", 150.4: "150", -0.001: "0"} {
		if got := fmtNum(v); got != want {
			t.Errorf("fmtNum(%v) = %q, want %q", v, got, want)
		}
	}
}
