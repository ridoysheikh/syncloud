package web

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

// TestContrastTiers keeps the dashboard's colors on their WCAG levels. Text
// has three tiers, so what matters more also reads stronger: values and
// headings (fg), labels (muted, AAA) and hints (faint, AA). The edges of
// controls and the focus outline meet the 3:1 of non-text contrast.
func TestContrastTiers(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "index.css"))
	if err != nil {
		t.Fatal(err)
	}
	colors := map[string]float64{}
	for _, m := range regexp.MustCompile(`--color-([a-z-]+):\s*#([0-9a-f]{6});`).FindAllStringSubmatch(string(b), -1) {
		n, _ := strconv.ParseUint(m[2], 16, 32)
		channel := func(shift int) float64 {
			c := float64(n>>shift&0xff) / 255
			if c <= 0.04045 {
				return c / 12.92
			}
			return math.Pow((c+0.055)/1.055, 2.4)
		}
		colors[m[1]] = 0.2126*channel(16) + 0.7152*channel(8) + 0.0722*channel(0)
	}
	ratio := func(a, b string) float64 {
		x, ok := colors[a]
		y, ok2 := colors[b]
		if !ok || !ok2 {
			t.Fatalf("index.css has no --color-%s or --color-%s", a, b)
		}
		return (math.Max(x, y) + 0.05) / (math.Min(x, y) + 0.05)
	}
	for _, tier := range []struct {
		colors   []string
		min, max float64
	}{
		{[]string{"fg"}, 12, 21},
		{[]string{"accent", "ok", "warn", "bad", "info"}, 7, 21},
		{[]string{"muted"}, 7, 11},
		{[]string{"faint"}, 4.5, 7},
	} {
		for _, c := range tier.colors {
			for _, bg := range []string{"bg", "surface", "raised", "hover"} {
				if r := ratio(c, bg); r < tier.min || r > tier.max {
					t.Errorf("%s on %s is %.2f:1, want %.1f–%.1f:1", c, bg, r, tier.min, tier.max)
				}
			}
		}
	}
	for _, c := range []string{"control", "line-accent"} {
		for _, bg := range []string{"bg", "surface"} {
			if r := ratio(c, bg); r < 3 {
				t.Errorf("%s on %s is %.2f:1, want at least 3:1", c, bg, r)
			}
		}
	}
}
