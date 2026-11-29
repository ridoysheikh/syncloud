package registry

import (
	"archive/tar"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// DockerArchive writes a layout's image as an archive "docker load" takes,
// named ref: for a server that needs the image before it has a registry.
func DockerArchive(dir, ref string, w io.Writer) error {
	_, man, err := layoutManifest(dir)
	if err != nil {
		return err
	}
	tw := tar.NewWriter(w)
	add := func(d Descriptor) (string, error) {
		path, err := blobPath(dir, d.Digest)
		if err != nil {
			return "", err
		}
		f, err := os.Open(path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return "", err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return "", err
		}
		name = filepath.ToSlash(name)
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: st.Size()}); err != nil {
			return "", err
		}
		_, err = io.Copy(tw, f)
		return name, err
	}
	config, err := add(man.Config)
	if err != nil {
		return err
	}
	layers := make([]string, 0, len(man.Layers))
	written := map[string]string{}
	for _, l := range man.Layers {
		name, ok := written[l.Digest] // an image may repeat a layer
		if !ok {
			if name, err = add(l); err != nil {
				return err
			}
			written[l.Digest] = name
		}
		layers = append(layers, name)
	}
	b, err := json.Marshal([]map[string]any{{"Config": config, "RepoTags": []string{ref}, "Layers": layers}})
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(b))}); err != nil {
		return err
	}
	if _, err := tw.Write(b); err != nil {
		return err
	}
	return tw.Close()
}
