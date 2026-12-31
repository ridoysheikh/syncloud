package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFilterKeepsSecretsOut(t *testing.T) {
	in := `{"name":"api","running":2,"healthy":true,
		"spec":{"image":"nginx:1","command":["run","--password=S3CRET-1"],"env":{"DB_PASSWORD":"S3CRET-2","A":"S3CRET-3"},"sharedEnv":{"K":"S3CRET-4"}},
		"secretAccessKey":"S3CRET-5","somethingNew":"S3CRET-6","nested":{"token":"S3CRET-7","list":[{"name":"x","value":"S3CRET-8"}]},
		"processes":{"env":["TOKEN=S3CRET-9"]},"url":"https://hooks.example/S3CRET-10",
		"message":"connect postgres://app:S3CRET-11@db:5432 password=S3CRET-12 Authorization: Bearer S3CRET-13abcdef"}`
	out, err := Filter("getService", []byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "S3CRET") {
		t.Fatalf("a secret got through: %s", out)
	}
	var got map[string]any
	_ = json.Unmarshal(out, &got)
	spec := got["spec"].(map[string]any)
	if got["name"] != "api" || got["running"] != 2.0 || got["healthy"] != true || spec["image"] != "nginx:1" {
		t.Errorf("debugging fields were lost: %s", out)
	}
	if names := spec["env"].([]any); len(names) != 2 || names[0] != "A" || names[1] != "DB_PASSWORD" {
		t.Errorf("env should be its names: %v", names)
	}
}

func TestFilterWithholdsWhatIsNotJSON(t *testing.T) {
	if _, err := Filter("getTraefikSettings", []byte("password: hunter2")); err == nil {
		t.Error("passed a response it cannot check")
	}
}

func TestDNSValuesAreReadable(t *testing.T) {
	out, _ := Filter("listDomainRecords", []byte(`{"items":[{"name":"www","type":"A","value":"203.0.113.7"}]}`))
	if !strings.Contains(string(out), "203.0.113.7") {
		t.Errorf("record value hidden: %s", out)
	}
}

func TestMergePatch(t *testing.T) {
	got, err := MergePatch([]byte(`{"image":"a","env":{"KEEP":"1","DROP":"2","SET":"3"},"ports":[{"name":"web"}]}`),
		[]byte(`{"env":{"DROP":null,"SET":"4","NEW":"5"},"ports":[{"name":"api"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"env":{"KEEP":"1","NEW":"5","SET":"4"},"image":"a","ports":[{"name":"api"}]}`
	if string(got) != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}
