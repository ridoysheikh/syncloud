package backup

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// StateFiles lists the files a standby controller needs beside the database,
// by name: what a bundle carries, plus the master key. The recovery key is in
// neither.
func StateFiles(dataDir string, hostFiles map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for name, file := range hostFiles {
		if _, err := os.Stat(file); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		out[name] = file
	}
	err := filepath.WalkDir(dataDir, func(file string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed while the walk ran
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dataDir, file)
		if err != nil || rel == "." {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipped(rel) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && StateName(rel) {
			out[rel] = file
		}
		return nil
	})
	return out, err
}

// StateName reports whether name is one a standby may be sent: a clean
// relative path to a file a bundle carries, a master key or a host file.
func StateName(name string) bool {
	if name != path.Clean(name) || !filepath.IsLocal(name) || name == "." {
		return false
	}
	switch {
	case name == "master.key", name == "master.key.wrapped", strings.HasPrefix(name, "host/"):
		return true
	}
	return !skipped(name)
}
