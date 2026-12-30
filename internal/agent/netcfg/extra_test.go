package netcfg

import (
	"errors"
	"net/netip"
	"slices"
	"testing"
)

// fakeIface is an interface's addresses and the record of what was added.
type fakeIface struct {
	on, saved []netip.Addr
	addErr    error
}

func (f *fakeIface) ops() extraOps {
	return extraOps{
		Present: func() ([]netip.Addr, error) { return slices.Clone(f.on), nil },
		Add: func(a netip.Addr) error {
			if f.addErr != nil {
				return f.addErr
			}
			if !slices.Contains(f.saved, a) {
				return errors.New("added before it was recorded")
			}
			f.on = append(f.on, a)
			return nil
		},
		Del: func(a netip.Addr) error {
			f.on = slices.DeleteFunc(f.on, func(x netip.Addr) bool { return x == a })
			return nil
		},
		Load: func() []netip.Addr { return slices.Clone(f.saved) },
		Save: func(l []netip.Addr) error { f.saved = slices.Clone(l); return nil },
	}
}

func TestAgentRemovesOnlyItsOwnAddresses(t *testing.T) {
	a := netip.MustParseAddr
	own, floating, byHand := a("198.51.100.1"), a("192.0.2.10"), a("192.0.2.20")
	f := &fakeIface{on: []netip.Addr{own, byHand}}

	// byHand is wanted too, but it was there already: it is not ours.
	if err := syncExtra([]netip.Addr{floating, byHand}, f.ops()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.on, []netip.Addr{own, byHand, floating}) || !slices.Equal(f.saved, []netip.Addr{floating}) {
		t.Fatalf("on %v, ours %v", f.on, f.saved)
	}
	// The address moves away: only the one added goes.
	if err := syncExtra(nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.on, []netip.Addr{own, byHand}) || len(f.saved) != 0 {
		t.Fatalf("on %v, ours %v", f.on, f.saved)
	}
}

func TestAgentForgetsAddressesThatAreGone(t *testing.T) {
	a := netip.MustParseAddr
	floating := a("192.0.2.10")
	// A reboot took the address away; later someone set it by hand.
	f := &fakeIface{saved: []netip.Addr{floating}}
	if err := syncExtra(nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	f.on = []netip.Addr{floating}
	if err := syncExtra(nil, f.ops()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.on, []netip.Addr{floating}) {
		t.Errorf("removed an address it had not added: %v", f.on)
	}
	// A failed add is not recorded as ours.
	f = &fakeIface{addErr: errors.New("no permission")}
	if err := syncExtra([]netip.Addr{floating}, f.ops()); err == nil || len(f.saved) != 0 {
		t.Errorf("err %v, ours %v", err, f.saved)
	}
}
