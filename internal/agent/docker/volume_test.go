package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestVolumes(t *testing.T) {
	var made map[string]any
	c := fakeDaemon(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + strings.TrimPrefix(r.URL.Path, "/"+APIVersion) {
		case "POST /volumes/create":
			_ = json.NewDecoder(r.Body).Decode(&made)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": made["Name"]})
		case "GET /volumes/mine":
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": "mine", "Labels": map[string]string{"a": "b"}})
		case "GET /volumes/bare":
			_ = json.NewEncoder(w).Encode(map[string]any{"Name": "bare", "Labels": nil})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "no such volume"})
		}
	})
	ctx := context.Background()
	if err := c.CreateVolume(ctx, "mine", map[string]string{"a": "b"}); err != nil {
		t.Fatal(err)
	}
	if made["Name"] != "mine" || made["Labels"].(map[string]any)["a"] != "b" {
		t.Errorf("created %v", made)
	}
	for name, want := range map[string]struct {
		found bool
		label string
	}{"mine": {true, "b"}, "bare": {true, ""}, "none": {false, ""}} {
		labels, found, err := c.VolumeLabels(ctx, name)
		if err != nil || found != want.found || labels["a"] != want.label {
			t.Errorf("%s: %v %v %v", name, labels, found, err)
		}
	}
}
