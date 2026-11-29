package dbs

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

type fakeKey struct {
	dump    string
	expires int64 // unix milliseconds; 0: never
}

// fakeValkey answers the commands a snapshot copy uses.
type fakeValkey struct {
	mu  sync.Mutex
	dbs map[int]map[string]fakeKey
}

func startFakeValkey(t *testing.T, f *fakeValkey) *redis.Client {
	t.Helper()
	if f.dbs == nil {
		f.dbs = map[int]map[string]fakeKey{}
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	c := redis.NewClient(&redis.Options{Addr: l.Addr().String()})
	t.Cleanup(func() { c.Close() })
	return c
}

func (f *fakeValkey) serve(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	db := 0
	number := func(prefix byte) (int, error) {
		line, err := r.ReadString('\n')
		if err != nil || len(line) < 3 || line[0] != prefix {
			return 0, io.ErrUnexpectedEOF
		}
		return strconv.Atoi(strings.TrimSpace(line[1:]))
	}
	for {
		n, err := number('*')
		if err != nil {
			return
		}
		args := make([]string, n)
		for i := range args {
			size, err := number('$')
			if err != nil {
				return
			}
			b := make([]byte, size+2)
			if _, err := io.ReadFull(r, b); err != nil {
				return
			}
			args[i] = string(b[:size])
		}
		if _, err := io.WriteString(c, f.reply(&db, args)); err != nil {
			return
		}
	}
}

func bulk(s string) string { return fmt.Sprintf("$%d\r\n%s\r\n", len(s), s) }

func (f *fakeValkey) reply(db *int, a []string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UnixMilli()
	switch strings.ToUpper(a[0]) {
	case "CLIENT", "PING":
		return "+OK\r\n"
	case "SELECT":
		*db, _ = strconv.Atoi(a[1])
		return "+OK\r\n"
	case "INFO":
		s := "# Keyspace\r\n"
		for n, keys := range f.dbs {
			if len(keys) > 0 {
				s += fmt.Sprintf("db%d:keys=%d,expires=0,avg_ttl=0\r\n", n, len(keys))
			}
		}
		return bulk(s)
	case "SCAN":
		var keys []string
		for k := range f.dbs[*db] {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		s := "*2\r\n" + bulk("0") + fmt.Sprintf("*%d\r\n", len(keys))
		for _, k := range keys {
			s += bulk(k)
		}
		return s
	case "DUMP":
		if k, ok := f.dbs[*db][a[1]]; ok {
			return bulk(k.dump)
		}
		return "$-1\r\n"
	case "PTTL":
		k, ok := f.dbs[*db][a[1]]
		switch {
		case !ok:
			return ":-2\r\n"
		case k.expires == 0:
			return ":-1\r\n"
		}
		return fmt.Sprintf(":%d\r\n", max(0, k.expires-now))
	case "RESTORE":
		ttl, _ := strconv.ParseInt(a[2], 10, 64)
		abs := slices.ContainsFunc(a[4:], func(s string) bool { return strings.EqualFold(s, "ABSTTL") })
		k := fakeKey{dump: a[3]}
		if ttl > 0 {
			k.expires = ttl
			if !abs {
				k.expires = now + ttl
			}
		}
		if f.dbs[*db] == nil {
			f.dbs[*db] = map[string]fakeKey{}
		}
		delete(f.dbs[*db], a[1])
		if k.expires == 0 || k.expires > now {
			f.dbs[*db][a[1]] = k
		}
		return "+OK\r\n"
	}
	return "-ERR unknown command '" + a[0] + "'\r\n"
}

// A snapshot holds every logical database, and a key expires when it would
// have, however much later the snapshot is loaded.
func TestSnapshotCopiesEveryDatabaseAndExpiry(t *testing.T) {
	ctx := context.Background()
	soon := time.Now().Add(300 * time.Millisecond).UnixMilli()
	later := time.Now().Add(time.Hour).UnixMilli()
	src := &fakeValkey{dbs: map[int]map[string]fakeKey{
		0: {"plain": {dump: "a"}, "session": {dump: "b", expires: later}, "lock": {dump: "c", expires: soon}},
		3: {"queue": {dump: "d"}},
	}}
	var buf bytes.Buffer
	w := newSnapWriter(&buf)
	n, err := writeSnapshot(ctx, startFakeValkey(t, src), w)
	if err != nil || n != 4 {
		t.Fatalf("copied %d keys: %v", n, err)
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond) // "lock" expires before the load
	dst := &fakeValkey{}
	if _, err := loadSnapshot(ctx, startFakeValkey(t, dst), &buf); err != nil {
		t.Fatal(err)
	}
	dst.mu.Lock()
	defer dst.mu.Unlock()
	if dst.dbs[3]["queue"].dump != "d" {
		t.Errorf("database 3: %+v", dst.dbs)
	}
	if dst.dbs[0]["plain"].dump != "a" || dst.dbs[0]["plain"].expires != 0 {
		t.Errorf("plain: %+v", dst.dbs[0]["plain"])
	}
	if got := dst.dbs[0]["session"].expires; got < later-2000 || got > later+2000 {
		t.Errorf("session expires at %d, want %d", got, later)
	}
	if k, ok := dst.dbs[0]["lock"]; ok {
		t.Errorf("an expired key came back: %+v", k)
	}
}
