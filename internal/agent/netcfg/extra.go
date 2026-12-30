package netcfg

// Floating IPs (Phase 30c): the controller names the addresses this node
// holds, and the node sets them on its public interface. Only addresses it
// added are ever removed, so what was there before stays.

import (
	"bytes"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// extraFile records the addresses the node added.
const extraFile = "extra-addresses"

type extraOps struct {
	Present func() ([]netip.Addr, error) // every address on the node
	Add     func(netip.Addr) error
	Del     func(netip.Addr) error
	Load    func() []netip.Addr
	Save    func([]netip.Addr) error
}

// syncExtra makes the added addresses equal to want, as far as they are ours.
func syncExtra(want []netip.Addr, ops extraOps) error {
	added := ops.Load()
	if len(want) == 0 && len(added) == 0 {
		return nil
	}
	present, err := ops.Present()
	if err != nil {
		return err
	}
	var errs []error
	// What is gone (a reboot) is no longer ours, whoever sets it next.
	ours := slices.DeleteFunc(slices.Clone(added), func(a netip.Addr) bool { return !slices.Contains(present, a) })
	for _, a := range slices.Clone(ours) {
		if slices.Contains(want, a) {
			continue
		}
		if err := ops.Del(a); err != nil {
			errs = append(errs, err)
			continue
		}
		ours = slices.DeleteFunc(ours, func(x netip.Addr) bool { return x == a })
	}
	if !slices.Equal(ours, added) {
		if err := ops.Save(ours); err != nil {
			return err
		}
	}
	for _, a := range want {
		if slices.Contains(present, a) {
			continue
		}
		// Recorded first: a crash must not leave an address nobody removes.
		if err := ops.Save(append(slices.Clone(ours), a)); err != nil {
			return err
		}
		if err := ops.Add(a); err != nil {
			errs = append(errs, err)
			if err := ops.Save(ours); err != nil {
				return err
			}
			continue
		}
		ours = append(ours, a)
	}
	return errors.Join(errs...)
}

func loadExtra(dir string) []netip.Addr {
	b, err := os.ReadFile(filepath.Join(dir, extraFile))
	if err != nil {
		return nil
	}
	return parseAddrs(strings.Fields(string(b)))
}

func saveExtra(dir string, list []netip.Addr) error {
	var b bytes.Buffer
	for _, a := range list {
		b.WriteString(a.String() + "\n")
	}
	path := filepath.Join(dir, extraFile)
	if err := os.WriteFile(path+".tmp", b.Bytes(), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func parseAddrs(list []string) (out []netip.Addr) {
	for _, s := range list {
		if a, err := netip.ParseAddr(s); err == nil {
			out = append(out, a)
		}
	}
	return out
}
