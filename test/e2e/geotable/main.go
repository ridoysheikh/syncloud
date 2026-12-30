// Command geotable writes a location table for the test network, so the
// global DNS test needs no download. Each argument is address=lat,lon; the
// output is what the controller keeps in <data>/geodb/table.bin.
package main

import (
	"fmt"
	"log"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ridoysheikh/syncloud/internal/geodns"
)

func main() {
	places := map[netip.Addr]geodns.Location{}
	var addrs []netip.Addr
	for _, arg := range os.Args[1:] {
		ip, at, ok := strings.Cut(arg, "=")
		lat, lon, ok2 := strings.Cut(at, ",")
		a, err := netip.ParseAddr(ip)
		y, err2 := strconv.ParseFloat(lat, 64)
		x, err3 := strconv.ParseFloat(lon, 64)
		if !ok || !ok2 || err != nil || err2 != nil || err3 != nil {
			log.Fatalf("want address=lat,lon, got %q", arg)
		}
		places[a], addrs = geodns.Location{Lat: y, Lon: x}, append(addrs, a)
	}
	slices.SortFunc(addrs, netip.Addr.Compare)
	var b geodns.Builder
	for _, a := range addrs {
		if err := b.Add(a, a, places[a]); err != nil {
			log.Fatal(err)
		}
	}
	// This month's name, so the controller does not fetch one.
	fmt.Printf("%s\n", time.Now().UTC().Format("2006-01"))
	os.Stdout.Write(b.Table().Marshal())
}
