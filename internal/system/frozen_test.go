package system

import "testing"

func TestFrozenGitServerIsMadeAnew(t *testing.T) {
	spec := func(frozen bool) map[string]string {
		return gitServerSpec(Config{GitServer: &GitServerConfig{RootURL: "https://git.example.com/", Frozen: frozen}}).Env
	}
	if _, ok := spec(false)["SYNCLOUD_FROZEN"]; ok {
		t.Error("set when not frozen")
	}
	if spec(true)["SYNCLOUD_FROZEN"] != "1" {
		t.Error("a frozen server's settings do not differ")
	}
}
