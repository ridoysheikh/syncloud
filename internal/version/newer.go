package version

import (
	"strconv"
	"strings"
)

// Newer reports whether release a comes after release b. A pre-release comes
// before the release it leads to; what is not a version is never newer.
func Newer(a, b string) bool {
	an, ap, aok := parse(a)
	bn, bp, bok := parse(b)
	if !aok || !bok {
		return false
	}
	for i := range an {
		if an[i] != bn[i] {
			return an[i] > bn[i]
		}
	}
	switch {
	case ap == bp:
		return false
	case ap == "":
		return true
	case bp == "":
		return false
	}
	return ap > bp
}

func parse(v string) (n [3]int, pre string, ok bool) {
	v, pre, _ = strings.Cut(strings.TrimPrefix(v, "v"), "-")
	parts := strings.Split(v, ".")
	if len(parts) != 3 {
		return n, pre, false
	}
	for i, p := range parts {
		x, err := strconv.Atoi(p)
		if err != nil {
			return n, pre, false
		}
		n[i] = x
	}
	return n, pre, true
}
