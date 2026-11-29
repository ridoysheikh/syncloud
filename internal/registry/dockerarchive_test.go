package registry

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDockerArchive(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "blobs", "sha256"), 0o755); err != nil {
		t.Fatal(err)
	}
	blob := func(mediaType, body string) Descriptor {
		d, err := writeBlob(dir, mediaType, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	config := blob("application/vnd.oci.image.config.v1+json", `{"os":"linux"}`)
	one, two := blob(mediaLayerGzip, "first layer"), blob(mediaLayerGzip, "second layer")
	blob(mediaLayerGzip, "not part of the image")
	mb, _ := json.Marshal(ociManifest{SchemaVersion: 2, MediaType: mediaManifest, Config: config, Layers: []Descriptor{one, two}})
	man := blob(mediaManifest, string(mb))
	ib, _ := json.Marshal(ociIndex{SchemaVersion: 2, Manifests: []Descriptor{man}})
	if err := os.WriteFile(filepath.Join(dir, "index.json"), ib, 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := DockerArchive(dir, "syncloud-postgres:18-r3", &out); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	tr := tar.NewReader(&out)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		files[h.Name] = string(b)
	}
	path := func(d Descriptor) string { return "blobs/sha256/" + strings.TrimPrefix(d.Digest, "sha256:") }
	var list []struct {
		Config   string
		RepoTags []string
		Layers   []string
	}
	if err := json.Unmarshal([]byte(files["manifest.json"]), &list); err != nil || len(list) != 1 {
		t.Fatalf("manifest.json: %v %q", err, files["manifest.json"])
	}
	m := list[0]
	if m.Config != path(config) || !slices.Equal(m.RepoTags, []string{"syncloud-postgres:18-r3"}) || !slices.Equal(m.Layers, []string{path(one), path(two)}) {
		t.Errorf("%+v", m)
	}
	if len(files) != 4 || files[path(config)] != `{"os":"linux"}` || files[path(one)] != "first layer" || files[path(two)] != "second layer" {
		t.Errorf("files %v", files)
	}
}
