package system

import (
	"regexp"
	"testing"
)

// The PostgreSQL images are public on Docker Hub. The digest pins the exact
// build: a tag there can be pushed again.
func TestPostgresImagesArePinnedOnDockerHub(t *testing.T) {
	if len(PostgresImages) != len(PostgresTags) {
		t.Fatalf("images %v, tags %v", PostgresImages, PostgresTags)
	}
	for major, tag := range PostgresTags {
		re := regexp.MustCompile(`^docker\.io/ridoysheikh778/syncloud-postgres:` + regexp.QuoteMeta(tag) + `@sha256:[0-9a-f]{64}$`)
		if img := PostgresImages[major]; !re.MatchString(img) {
			t.Errorf("PostgreSQL %s: image %q does not match %s", major, img, re)
		}
	}
}
