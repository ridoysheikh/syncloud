package system

import "testing"

// In a drill the registry takes no writes and the Git server sends nothing
// outside.
func TestDrillSystemTasks(t *testing.T) {
	specs := Specs(Config{Drill: true, RegistryRealm: "https://x/token", RegistryS3: &RegistryS3{URL: "http://s3", Bucket: "b"},
		GitServer: &GitServerConfig{RootURL: "https://git.example.com/", SecretKey: "k", InternalToken: "t"}})
	env := map[string]map[string]string{}
	for _, s := range specs {
		env[s.TaskId] = s.Env
	}
	r := env["sys-registry"]
	if r["REGISTRY_STORAGE_MAINTENANCE_READONLY"] != `{"enabled": true}` || r["REGISTRY_STORAGE_MAINTENANCE_UPLOADPURGING"] != `{"enabled": false}` {
		t.Errorf("registry: %v", r)
	}
	g := env[GitServerTaskID]
	if g["GITEA__mirror__ENABLED"] != "false" || g["GITEA__webhook__ALLOWED_HOST_LIST"] != "loopback" {
		t.Errorf("git server: %v", g)
	}
	for _, s := range Specs(Config{RegistryRealm: "https://x/token"}) {
		if s.TaskId == "sys-registry" && s.Env["REGISTRY_STORAGE_MAINTENANCE_UPLOADPURGING"] != "" {
			t.Error("outside a drill the registry is as before")
		}
	}
}
