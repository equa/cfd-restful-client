package main

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func mustCfg(t *testing.T, s string) map[string]any {
	t.Helper()
	cfg := map[string]any{}
	if err := json.Unmarshal([]byte(s), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func svc(st *stackConfig, key string) *service {
	for _, s := range st.Services {
		if s.Key == key {
			return s
		}
	}
	return nil
}

func TestResolveStackDefaults(t *testing.T) {
	st, err := resolveStack(map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if st.Engine != "podman" || st.Net != "cfd-net" || st.Volume != "cfd-home" {
		t.Fatalf("defaults: %+v", st)
	}
	be := svc(st, "backend")
	if _, set := be.Env["FILESERVER_URL"]; set {
		t.Error("backend must not set FILESERVER_URL by default")
	}
	if be.Env["CFD_N_CORES"] != "12" {
		t.Errorf("CFD_N_CORES = %q", be.Env["CFD_N_CORES"])
	}
	if got := svc(st, "viz").Volumes; !reflect.DeepEqual(got, []string{"cfd-home:/home/cfd/run:ro"}) {
		t.Errorf("viz volumes = %v", got)
	}
	// Defaults must not leak between calls (finish edits the slices in place).
	st2, _ := resolveStack(mustCfg(t, `{"containers": {"volume": "other"}}`))
	if got := svc(st2, "backend").Volumes[0]; got != "other:/home/cfd/run" {
		t.Errorf("renamed volume mount = %q", got)
	}
	st3, _ := resolveStack(map[string]any{})
	if got := svc(st3, "backend").Volumes[0]; got != "cfd-home:/home/cfd/run" {
		t.Errorf("defaults changed by an earlier call: %q", got)
	}
}

func TestResolveStackOverrides(t *testing.T) {
	st, err := resolveStack(mustCfg(t, `{"containers": {
		"net": "n1",
		"backend": {"image": "img:1", "env": {"CFD_N_CORES": 8, "FOAM_OPMPI_FLAGS": "--bind-to core",
		            "CFD_PORT": null}},
		"frontend": {"ports": ["9090:80"]},
		"viz": {"command": ["sleep", "1"]}
	}}`))
	if err != nil {
		t.Fatal(err)
	}
	be := svc(st, "backend")
	if st.Net != "n1" || be.Image != "img:1" || be.Env["CFD_N_CORES"] != "8" ||
		be.Env["FOAM_OPMPI_FLAGS"] != "--bind-to core" {
		t.Errorf("backend = %+v", be)
	}
	if _, set := be.Env["CFD_PORT"]; set {
		t.Error("null should remove CFD_PORT")
	}
	if be.Env["ENABLE_BACKEND"] != "1" {
		t.Error("env must merge, not replace")
	}
	if got := svc(st, "frontend").Ports; !reflect.DeepEqual(got, []string{"9090:80"}) {
		t.Errorf("frontend ports = %v", got)
	}
}

func TestResolveStackRejectsTypos(t *testing.T) {
	for _, c := range []string{
		`{"containers": {"backnd": {}}}`,
		`{"containers": {"backend": {"imgae": "x"}}}`,
		`{"containers": {"backend": {"ports": "5001:5001"}}}`,
		`{"containers": {"net": ""}}`,
		`{"containers": []}`,
	} {
		if _, err := resolveStack(mustCfg(t, c)); err == nil {
			t.Errorf("%s: expected an error", c)
		}
	}
}

func TestRunArgs(t *testing.T) {
	st, _ := resolveStack(mustCfg(t, `{"containers": {"backend": {"env": {"FOAM_OPMPI_FLAGS": "a b"}}}}`))
	got := strings.Join(st.runArgs(svc(st, "backend")), " | ")
	want := strings.Join([]string{"run", "-d", "--name", "cfd-api", "--network", "cfd-net",
		"--restart", "unless-stopped", "--user", "cfd",
		"-e", "CFD_N_CORES=12", "-e", "CFD_PORT=5001", "-e", "CFD_SRV_HOME=/opt/cfd",
		"-e", "ENABLE_BACKEND=1", "-e", "ENABLE_FILESERVER=1", "-e", "FOAM_OPMPI_FLAGS=a b",
		"-p", "5001:5001", "-v", "cfd-home:/home/cfd/run",
		"ghcr.io/equa/cfd-backend:beta", "/opt/cfd/bin/start-cfd-service.sh"}, " | ")
	if got != want {
		t.Errorf("runArgs:\n got  %s\n want %s", got, want)
	}
}
