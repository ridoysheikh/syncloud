package store

import (
	"strconv"
	"strings"
)

// LatestSchema is the newest migration this release knows. A database that a
// newer release has migrated is not one this release may run.
func LatestSchema() (latest int64) {
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		return 0
	}
	for _, e := range entries {
		number, _, _ := strings.Cut(e.Name(), "_")
		if n, err := strconv.ParseInt(number, 10, 64); err == nil {
			latest = max(latest, n)
		}
	}
	return latest
}
