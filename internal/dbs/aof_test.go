package dbs

import (
	"crypto/rand"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// docker runs the CLI and returns its output.
func dockerCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// crashedVolume holds one key and an append-only file whose last write never
// reached the disk: tail bytes of zeros, as a power cut leaves them.
func crashedVolume(t *testing.T, image string, tail int) string {
	t.Helper()
	vol := "syncloud-test-aof-" + strings.ToLower(rand.Text()[:10])
	t.Cleanup(func() { dockerCLI(t, "volume", "rm", "-f", vol) })
	script := `valkey-server --dir /data --appendonly yes --save "" --daemonize yes >/dev/null
until valkey-cli ping >/dev/null 2>&1; do sleep 0.1; done
valkey-cli set kept yes >/dev/null
valkey-cli shutdown nosave >/dev/null 2>&1
sleep 0.5
for f in /data/appendonlydir/*.incr.aof; do head -c "$TAIL" /dev/zero >> "$f"; done`
	if out, err := dockerCLI(t, "run", "--rm", "--network", "none", "-e", "TAIL="+strconv.Itoa(tail), "-v", vol+":/data", image, "sh", "-c", script); err != nil {
		t.Fatalf("prepare: %v\n%s", err, out)
	}
	return vol
}

// startMember runs the member's command on vol and reports whether it answers.
func startMember(t *testing.T, image, vol string) (name string, up bool) {
	t.Helper()
	name = vol + "-m"
	t.Cleanup(func() { dockerCLI(t, "rm", "-f", name) })
	args := []string{"run", "-d", "--name", name, "--network", "none", "-v", vol + ":/data"}
	for _, e := range []string{"PERSISTENCE=aof", "POLICY=noeviction", "MAXMEMORY=64", "SELF=localhost", "INITIAL=localhost", "SENTINELS=", "NAME=t", "ADMIN_PASS=a", "PASS=p"} {
		args = append(args, "-e", e)
	}
	args = append(args, image)
	if out, err := dockerCLI(t, append(args, memberCommand("aof")...)...); err != nil {
		t.Fatalf("start: %v\n%s", err, out)
	}
	for range 50 {
		if out, _ := dockerCLI(t, "exec", name, "valkey-cli", "-a", "p", "--no-auth-warning", "get", "kept"); out == "yes" {
			return name, true
		}
		if state, _ := dockerCLI(t, "inspect", "-f", "{{.State.Running}}", name); state != "true" {
			return name, false
		}
		time.Sleep(200 * time.Millisecond)
	}
	return name, false
}

func TestMemberStartsAfterACrash(t *testing.T) {
	image := Images[DefaultVersion]
	if _, err := exec.Command("docker", "image", "inspect", image).Output(); err != nil {
		t.Skipf("needs Docker and %s", image)
	}
	t.Run("a half-written tail is cut and kept", func(t *testing.T) {
		name, up := startMember(t, image, crashedVolume(t, image, 217))
		logs, _ := dockerCLI(t, "logs", name)
		if !up {
			t.Fatalf("did not start:\n%s", logs)
		}
		if out, _ := dockerCLI(t, "exec", name, "sh", "-c", "cat /data/aof-cut-* | wc -c"); out != "217" {
			t.Fatalf("kept bytes: %q\n%s", out, logs)
		}
	})
	t.Run("larger damage is left for a person", func(t *testing.T) {
		name, up := startMember(t, image, crashedVolume(t, image, 2<<20))
		if logs, _ := dockerCLI(t, "logs", name); up || !strings.Contains(logs, "append only file") {
			t.Fatalf("started=%v\n%s", up, logs)
		}
	})
}
