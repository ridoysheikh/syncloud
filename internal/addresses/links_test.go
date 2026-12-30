package addresses

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

func TestStoreKeepsLinkedAddresses(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "p1", Name: "h", Type: "hetzner", ConfigEnc: []byte("x"), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	link := store.FloatingIP{ID: "f1", ProviderID: "p1", AddressID: "7", IP: "198.51.100.7", Project: "shop", Configure: true, CreatedAt: time.Now()}
	if err := st.PutFloatingIP(ctx, link); err != nil {
		t.Fatal(err)
	}
	again := link
	again.ID = "f2"
	if err := st.PutFloatingIP(ctx, again); !errors.Is(err, store.ErrNameTaken) {
		t.Fatalf("the same address twice: %v", err)
	}

	links := StoreLinks{st}
	moved := time.Unix(1_700_000_000, 0).UTC()
	if err := links.Held(ctx, "f1", "node1", moved); err != nil {
		t.Fatal(err)
	}
	// Seeing the holder again is not a move.
	if err := links.Held(ctx, "f1", "node2", time.Time{}); err != nil {
		t.Fatal(err)
	}
	got, err := links.Floating(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := Floating{ID: "f1", ProviderID: "p1", AddressID: "7", IP: ip("198.51.100.7"), Project: "shop", Configure: true, Holder: "node2", MovedAt: moved}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	if err := st.DeleteCloudProvider(ctx, "p1"); !errors.Is(err, store.ErrInUse) {
		t.Fatalf("deleting a provider with a linked address: %v", err)
	}
	if err := st.DeleteFloatingIP(ctx, "f1"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteFloatingIP(ctx, "f1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleting it twice: %v", err)
	}
	if err := st.DeleteCloudProvider(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
}

func TestStoreKeepsLinkedBalancers(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.PutCloudProvider(ctx, store.CloudProvider{ID: "p1", Name: "h", Type: "hetzner", ConfigEnc: []byte("x"), CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	link := store.CloudBalancer{ID: "b1", ProviderID: "p1", BalancerID: "7", Project: "shop", CreatedAt: time.Now()}
	if err := st.PutCloudBalancer(ctx, link); err != nil {
		t.Fatal(err)
	}
	again := link
	again.ID = "b2"
	if err := st.PutCloudBalancer(ctx, again); !errors.Is(err, store.ErrNameTaken) {
		t.Fatalf("the same balancer twice: %v", err)
	}
	links := StoreLinks{st}
	seen := ProviderBalancer{ID: "b1", ProviderID: "p1", BalancerID: "7", Project: "shop", Name: "front",
		IPs: []netip.Addr{ip("192.0.2.50"), ip("2001:db8::50")}, Sources: []netip.Addr{ip("10.0.0.9")}, ProxyProtocol: true, Forwards: true, Note: "n"}
	if err := links.Seen(ctx, seen); err != nil {
		t.Fatal(err)
	}
	got, err := links.Balancers(ctx)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0], seen) {
		t.Fatalf("got %+v %v", got, err)
	}
	if err := st.DeleteCloudProvider(ctx, "p1"); !errors.Is(err, store.ErrInUse) {
		t.Fatalf("deleting a provider with a linked balancer: %v", err)
	}
	if err := st.DeleteCloudBalancer(ctx, "b1"); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteCloudBalancer(ctx, "b1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("deleting it twice: %v", err)
	}
}
