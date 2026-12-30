// Command lbclient is a visitor outside the cluster for the load balancer
// failover test (Phase 30c). Every second it asks for a page: it resolves the
// name, keeps the answer for its TTL as a resolver does, and connects to one
// of the addresses. It is the unluckiest visitor: while the preferred address
// is in the answer, that is the one it uses.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"time"

	mdns "github.com/miekg/dns"
)

type resolver struct {
	server, name string
	ips          []string
	until        time.Time
}

func (r *resolver) lookup() []string {
	if time.Now().Before(r.until) {
		return r.ips
	}
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(r.name), mdns.TypeA)
	in, _, err := (&mdns.Client{Timeout: time.Second}).Exchange(m, r.server)
	if err != nil {
		return r.ips // a resolver with no answer keeps trying with what it had
	}
	var ips []string
	ttl := uint32(0)
	for _, rr := range in.Answer {
		if a, ok := rr.(*mdns.A); ok {
			ips = append(ips, a.A.String())
			ttl = a.Hdr.Ttl
		}
	}
	slices.Sort(ips)
	r.ips, r.until = ips, time.Now().Add(time.Duration(ttl)*time.Second)
	return ips
}

func main() {
	server := flag.String("dns", "", "DNS server (host:port)")
	name := flag.String("name", "", "name to visit")
	prefer := flag.String("prefer", "", "address used while the answer holds it")
	host := flag.String("host", "", "Host header")
	duration := flag.Duration("duration", time.Minute, "how long to visit")
	flag.Parse()

	res := &resolver{server: *server, name: *name}
	client := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	visit := func(ip string) error {
		req, err := http.NewRequest("GET", "http://"+net.JoinHostPort(ip, "80")+"/hostname", nil)
		if err != nil {
			return err
		}
		req.Host = *host
		resp, err := client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}

	start := time.Now()
	var failingSince time.Time
	var longest time.Duration
	requests, failures := 0, 0
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for time.Since(start) < *duration {
		at := time.Now()
		ips := res.lookup()
		ip := ""
		if len(ips) > 0 {
			ip = ips[0]
		}
		if slices.Contains(ips, *prefer) {
			ip = *prefer
		}
		err := fmt.Errorf("the name has no address")
		if ip != "" {
			err = visit(ip)
		}
		requests++
		if err != nil {
			failures++
			if failingSince.IsZero() {
				failingSince = at
			}
			log.Printf("fail %s: %v", ip, err)
		} else {
			if !failingSince.IsZero() {
				longest = max(longest, at.Sub(failingSince))
				failingSince = time.Time{}
			}
			log.Printf("ok %s", ip)
		}
		<-tick.C
	}
	if !failingSince.IsZero() {
		longest = max(longest, time.Since(failingSince))
	}
	fmt.Printf("requests=%d failures=%d longest=%d\n", requests, failures, int(longest.Round(time.Second).Seconds()))
}
