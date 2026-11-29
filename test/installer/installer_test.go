// Package installer checks install.sh's arguments; nothing is installed.
package installer

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func run(t *testing.T, args ...string) (string, int) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("running as root: the script would go on to install")
	}
	cmd := exec.Command("bash", append([]string{"../../scripts/install.sh"}, args...)...)
	out, _ := cmd.CombinedOutput()
	return string(out), cmd.ProcessState.ExitCode()
}

func TestRestoreArguments(t *testing.T) {
	all := []string{"--restore", "--s3-endpoint", "https://s3.example.com", "--s3-bucket", "b", "--s3-prefix", "p",
		"--s3-access-key-id", "AK", "--s3-secret-key-file", "/s", "--recovery-key-file", "/k", "--yes", "--drill", "--take-over"}
	// Accepted: the script goes on to the checks that need root.
	if out, code := run(t, all...); code != 1 || !strings.Contains(out, "run as root") {
		t.Errorf("all restore options: %d %s", code, out)
	}
	if out, code := run(t, "--restore", "--restore-file", "/c.synbak"); code != 1 || !strings.Contains(out, "run as root") {
		t.Errorf("from a file: %d %s", code, out)
	}
	for _, args := range [][]string{
		{"--s3-bucket", "b"}, {"--drill"}, {"--take-over"}, {"--yes"}, {"--restore-file", "x"}, {"--recovery-key-file", "x"},
	} {
		if out, code := run(t, args...); code != 2 || !strings.Contains(out, "--restore") {
			t.Errorf("%v without --restore: %d %s", args, code, out)
		}
	}
	// Secrets are never plain arguments.
	for _, flag := range []string{"--s3-secret-access-key", "--recovery-key"} {
		if out, code := run(t, "--restore", flag, "value"); code != 2 || !strings.Contains(out, "unknown option") {
			t.Errorf("%s: %d %s", flag, code, out)
		}
	}
	out, _ := run(t, "--help")
	for _, want := range []string{"--restore", "--s3-endpoint", "--recovery-key-file", "--drill", "--take-over"} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %s", want)
		}
	}
}

func TestMoveArguments(t *testing.T) {
	all := []string{"--move-from", "https://old.example.com", "--move-pin", "sha256//abc", "--move-token-file", "/t", "--recovery-key-file", "/k", "--yes", "--version", "1.2.3"}
	if out, code := run(t, all...); code != 1 || !strings.Contains(out, "run as root") {
		t.Errorf("all move options: %d %s", code, out)
	}
	for _, args := range [][]string{{"--move-pin", "x"}, {"--move-token-file", "x"}} {
		if out, code := run(t, args...); code != 2 || !strings.Contains(out, "--move-from") {
			t.Errorf("%v without --move-from: %d %s", args, code, out)
		}
	}
	for _, extra := range [][]string{{"--restore"}, {"--drill"}, {"--s3-bucket", "b"}, {"--restore-file", "f"}, {"--take-over"}} {
		args := append([]string{"--move-from", "https://old"}, extra...)
		if out, code := run(t, args...); code != 2 || !strings.Contains(out, "--move-from") {
			t.Errorf("%v: %d %s", args, code, out)
		}
	}
	// The token is never a plain argument.
	if out, code := run(t, "--move-from", "https://old", "--move-token", "SYN-MOVE-X"); code != 2 || !strings.Contains(out, "unknown option") {
		t.Errorf("--move-token: %d %s", code, out)
	}
	out, _ := run(t, "--help")
	for _, want := range []string{"--move-from", "--move-token-file", "--move-pin"} {
		if !strings.Contains(out, want) {
			t.Errorf("help lacks %s", want)
		}
	}
}
