// Package backup makes encrypted backups of the controller (§13) and ships
// them to S3. A bundle holds a consistent SQLite snapshot (VACUUM INTO) and
// the key material in the data directory (CA, registry token key, …), sealed
// with the master key. The header carries the master key wrapped by the
// recovery key, so restoring needs the bundle plus the recovery key only.
package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/auth"
	"github.com/ridoysheikh/syncloud/internal/secrets"
	"github.com/ridoysheikh/syncloud/internal/store"
	"github.com/ridoysheikh/syncloud/internal/version"
)

const (
	magic  = "SYNBK1\n"
	aad    = "syncloud-backup-v1"
	dbName = "syncloud.db"
	// Ext is the bundle file extension.
	Ext = ".synbak"
)

// skipped are data-dir paths never put in a bundle: the live database (a
// snapshot is added instead), the unwrapped master key, one-time secrets,
// and transient files. images/ is the work folder system images are
// downloaded and unpacked in (hundreds of MB, fetched again when needed);
// upgrade/ holds downloaded releases, the previous binary and database
// snapshots for rolling back this server's last upgrades;
// dot-files and *.tmp are files being written (atomic replaces, unpacked
// layouts, downloads) that can vanish while the bundle is made.
func skipped(rel string) bool {
	rel = filepath.ToSlash(rel)
	// host/ and meta.json are written by every bundle (a restore leaves
	// them in the data directory).
	switch top, _, _ := strings.Cut(rel, "/"); top {
	// ha/, ha.json and copy.json are this server's own part among the
	// controllers: what it is, and whose data it holds. geodb/ is the location
	// database, downloaded again when needed.
	case "images", "upgrade", "host", "ha", "ha.json", "copy.json", "geodb", MetaFile:
		return true
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	base := path.Base(rel)
	switch {
	case strings.HasPrefix(base, dbName), strings.HasSuffix(base, ".tmp"),
		base == "master.key", base == "master.key.wrapped",
		base == "setup-token", base == "recovery-key", base == "local-join.token", base == "local-rejoin.token",
		base == idFile, base == claimFile:
		return true
	}
	return false
}

// MetaFile is the bundle entry that says what made it.
const MetaFile = "meta.json"

// Meta is what made a bundle: the release that restores it best.
type Meta struct {
	Version   string    `json:"version"`
	Commit    string    `json:"commit"`
	CreatedAt time.Time `json:"createdAt"`
}

// Create writes an encrypted bundle of dataDir to w.
func Create(ctx context.Context, st *store.Store, box *secrets.Box, dataDir string, w io.Writer) error {
	return CreateWith(ctx, st, box, dataDir, nil, w)
}

// CreateWith is Create with files from outside the data directory (the host's
// controller settings), by bundle name; missing ones are left out.
func CreateWith(ctx context.Context, st *store.Store, box *secrets.Box, dataDir string, hostFiles map[string]string, w io.Writer) error {
	snap := filepath.Join(dataDir, ".backup-"+auth.NewID("")+".db")
	defer os.Remove(snap)
	if _, err := st.W.ExecContext(ctx, `VACUUM INTO ?`, snap); err != nil {
		return fmt.Errorf("snapshot database: %w", err)
	}

	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	addBytes := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), ModTime: time.Now(), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	add := func(name, file string) error {
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(b)), ModTime: time.Now(), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = tw.Write(b)
		return err
	}
	if err := add(dbName, snap); err != nil {
		return err
	}
	meta, _ := json.Marshal(Meta{Version: version.Version, Commit: version.Commit, CreatedAt: time.Now().UTC()})
	if err := addBytes(MetaFile, meta); err != nil {
		return err
	}
	names := make([]string, 0, len(hostFiles))
	for name := range hostFiles {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := add(name, hostFiles[name]); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return fmt.Errorf("add %s: %w", name, err)
		}
	}
	err := filepath.WalkDir(dataDir, func(file string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // removed while the walk ran
		}
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dataDir, file)
		if err != nil {
			return err
		}
		if rel != "." && skipped(rel) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if err := add(filepath.ToSlash(rel), file); errors.Is(err, fs.ErrNotExist) {
			return nil // replaced or removed between the listing and the read
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("add files: %w", err)
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}

	wrapped := box.Wrapped()
	if len(wrapped) == 0 {
		return errors.New("no wrapped master key: backups need a recovery key")
	}
	if _, err := w.Write(header(wrapped)); err != nil {
		return err
	}
	_, err = w.Write(box.Seal(tgz.Bytes(), []byte(aad)))
	return err
}

func header(wrapped []byte) []byte {
	var hdr bytes.Buffer
	hdr.WriteString(magic)
	_ = binary.Write(&hdr, binary.BigEndian, uint32(len(wrapped)))
	hdr.Write(wrapped)
	return hdr.Bytes()
}

// split returns a bundle's wrapped master key and sealed body.
func split(bundle []byte) (wrapped, sealed []byte, err error) {
	if !bytes.HasPrefix(bundle, []byte(magic)) || len(bundle) < len(magic)+4 {
		return nil, nil, errors.New("not a SynCloud backup")
	}
	rest := bundle[len(magic):]
	n := binary.BigEndian.Uint32(rest[:4])
	if int(n) > len(rest)-4 {
		return nil, nil, errors.New("corrupt backup header")
	}
	return rest[4 : 4+n], rest[4+n:], nil
}

// ErrOtherMasterKey means a bundle was sealed with another master key
// (another install, or one from before a restore onto a new key).
var ErrOtherMasterKey = errors.New("the backup was made with another master key")

// ErrCurrent means a bundle already carries the current wrapped master key.
var ErrCurrent = errors.New("the backup already opens with the current recovery key")

// Rekey gives a bundle the box's current wrapped master key, so it opens
// with the current recovery key (Phase 19b). The body is checked to be
// sealed with the box's master key and is kept byte for byte. A bundle that
// already has the current key returns ErrCurrent and needs no upload.
func Rekey(bundle []byte, box *secrets.Box) ([]byte, error) {
	have, sealed, err := split(bundle)
	if err != nil {
		return nil, err
	}
	if _, err := box.Open(sealed, []byte(aad)); err != nil {
		return nil, ErrOtherMasterKey
	}
	wrapped := box.Wrapped()
	if len(wrapped) == 0 {
		return nil, errors.New("no wrapped master key")
	}
	if bytes.Equal(have, wrapped) {
		return nil, ErrCurrent
	}
	return append(header(wrapped), sealed...), nil
}

// Restore unpacks bundle into dataDir using the recovery key. dataDir must not
// hold a database unless force is set. It returns the restored file names.
func Restore(bundle []byte, recoveryKey, dataDir string, force bool) ([]string, error) {
	wrapped, sealed, err := split(bundle)
	if err != nil {
		return nil, err
	}
	master, err := secrets.Unwrap(wrapped, recoveryKey)
	if err != nil {
		return nil, err
	}
	box, err := secrets.New(master)
	if err != nil {
		return nil, err
	}
	tgz, err := box.Open(sealed, []byte(aad))
	if err != nil {
		return nil, fmt.Errorf("decrypt backup: %w", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, dbName)); err == nil && !force {
		return nil, fmt.Errorf("%s already has a database; stop the controller and pass --force to overwrite", dataDir)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	// Remove a previous database and its WAL so the snapshot is not mixed with them.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(filepath.Join(dataDir, dbName+suffix))
	}

	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		clean := filepath.Clean(filepath.FromSlash(h.Name))
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("unsafe path in backup: %q", h.Name)
		}
		dst := filepath.Join(dataDir, clean)
		if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
			return nil, err
		}
		// Public certificates are bind-mounted into containers and must stay readable.
		mode := os.FileMode(0o600)
		if strings.HasSuffix(clean, ".crt") {
			mode = 0o644
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(f, io.LimitReader(tr, h.Size)); err != nil {
			f.Close()
			return nil, err
		}
		if err := f.Close(); err != nil {
			return nil, err
		}
		names = append(names, h.Name)
	}
	if err := secrets.Restore(dataDir, master, wrapped); err != nil {
		return nil, err
	}
	return names, nil
}
