package netcfg

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReservePort(t *testing.T) {
	for _, tc := range []struct{ name, before, after string }{
		{"nothing reserved", "\n", "51820"},
		{"others are kept", "8080,9000-9010\n", "8080,9000-9010,51820"},
		{"already there", "51820\n", "51820\n"},
		{"inside a range", "51000-52000\n", "51000-52000\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "ip_local_reserved_ports")
			if err := os.WriteFile(f, []byte(tc.before), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := reservePort(f, 51820); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.after {
				t.Fatalf("reserved ports are %q, want %q", got, tc.after)
			}
		})
	}
}

func TestUDPHolder(t *testing.T) {
	proc := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proc, "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Docker's resolver on 127.0.0.11, with port 51820 (CA6C).
	table := "  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n" +
		"   0: 0B00007F:CA6C 00000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 5555 2 0\n"
	if err := os.WriteFile(filepath.Join(proc, "net", "udp"), []byte(table), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := udpHolder(proc, 51820); got != "a program on 127.0.0.11" {
		t.Errorf("unknown program: %q", got)
	}
	if got := udpHolder(proc, 51821); got != "" {
		t.Errorf("free port: %q", got)
	}
	if err := os.MkdirAll(filepath.Join(proc, "77", "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proc, "77", "comm"), []byte("dockerd\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("socket:[5555]", filepath.Join(proc, "77", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	if got := udpHolder(proc, 51820); got != "dockerd on 127.0.0.11" {
		t.Errorf("known program: %q", got)
	}
}
