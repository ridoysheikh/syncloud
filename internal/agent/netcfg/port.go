package netcfg

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The mesh port (51820) is among the ports the system gives to programs that
// ask for any free one. A program holding it keeps the node out of the mesh.

const reservedPortsFile = "/proc/sys/net/ipv4/ip_local_reserved_ports"

// reservePort adds port to the ports the system never picks by itself,
// keeping the ones already listed there.
func reservePort(file string, port int) error {
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	list := strings.TrimSpace(string(b))
	for _, r := range strings.Split(list, ",") {
		lo, hi, ranged := strings.Cut(r, "-")
		if !ranged {
			hi = lo
		}
		from, err1 := strconv.Atoi(lo)
		to, err2 := strconv.Atoi(hi)
		if err1 == nil && err2 == nil && from <= port && port <= to {
			return nil
		}
	}
	if list != "" {
		list += ","
	}
	return os.WriteFile(file, []byte(list+strconv.Itoa(port)), 0o644)
}

// udpHolder says who has the UDP port ("" when nobody is found).
func udpHolder(proc string, port int) string {
	ls, err := parseSockets(filepath.Join(proc, "net", "udp"), "udp")
	if err != nil {
		return ""
	}
	for _, l := range ls {
		if int(l.GetPort()) != port {
			continue
		}
		name := socketOwners(proc)[l.GetProcess()] // Process holds the inode here
		if name == "" {
			name = "a program"
		}
		return fmt.Sprintf("%s on %s", name, l.GetAddress())
	}
	return ""
}
