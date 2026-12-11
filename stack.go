package main

// The `stack` command group runs the cfd containers on this machine with plain
// podman (no compose: that would add a dependency to the customer's OS). It
// mirrors cfd-backend's compose.yml minus the standalone file server: cfd-api
// serves files itself. Built-in defaults match compose.yml; the config file's
// "containers" section overrides them. It never talks to a backend over HTTP,
// so it needs no backend from the config.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
)

const stackUsage = `usage: cfd-client stack <up [--pull] | down | status | config | machine ...>

  up [--pull]      (re)create the containers; --pull fetches the images first
  down             remove the containers and the network, keep the volume
  status           state of each enabled container (ok: true only if all run)
  config           dump the resolved container settings
  machine harden   Windows: cut the podman machine off from Windows (wsl.conf)
  machine status   Windows: check that the machine is still cut off
`

// service is one container of the stack, after defaults and config merged.
type service struct {
	Key     string            `json:"service"` // key in the config's "containers"
	Name    string            `json:"name"`    // container name, also its DNS name
	Enabled bool              `json:"enabled"`
	Image   string            `json:"image"`
	User    string            `json:"user,omitempty"`
	Restart string            `json:"restart"` // "" leaves the engine's default
	Env     map[string]string `json:"env"`
	Ports   []string          `json:"ports"`
	Volumes []string          `json:"volumes"`
	Args    []string          `json:"args"` // extra `run` options, before the image
	Command []string          `json:"command,omitempty"`
}

const defaultRestart = "unless-stopped"

// stackLabel tags every container `up` starts with the stack's network name,
// so `up` and `down` also find containers the config no longer names (a
// renamed, disabled or deleted service), which would otherwise keep their
// ports and keep the network in use.
const stackLabel = "cfd-client.stack"

// newService is a service with nothing set but its key-derived name; the
// built-in ones fill in the rest, a config-defined one must give an image.
func newService(key string) *service {
	return &service{
		Key:     key,
		Name:    "cfd-" + key,
		Enabled: true,
		Restart: defaultRestart,
		Env:     map[string]string{},
		Ports:   []string{},
		Volumes: []string{},
		Args:    []string{},
	}
}

type stackConfig struct {
	Engine   string         `json:"engine"`
	Net      string         `json:"net"`
	Volume   string         `json:"volume"`
	Machine  *machineConfig `json:"machine"`
	Services []*service     `json:"services"`
}

// volumeMark stands for the stack's volume name in any mount, the defaults'
// and the config's alike, so a configured "volume" renames it everywhere.
const volumeMark = "{volume}"

// defaultStack mirrors compose.yml's defaults. Start order matters little (the
// frontend resolves its upstreams at request time) but the backend goes first.
func defaultStack() *stackConfig {
	backend := newService("backend")
	backend.Name = "cfd-api"
	backend.Image = "ghcr.io/equa/cfd-backend:beta"
	backend.User = "cfd"
	// FILESERVER_URL is deliberately unset: when set, cfd-api fetches and
	// publishes cases over HTTP there, not in its own upload folder.
	// CFD_N_CORES is unset too: it isn't required, and setting it caps the
	// cores a run may use.
	backend.Env = map[string]string{
		"ENABLE_BACKEND":    "1",
		"ENABLE_FILESERVER": "1",
		"CFD_PORT":          "5001",
		"CFD_SRV_HOME":      "/opt/cfd",
		"FOAM_OPMPI_FLAGS":  "",
	}
	backend.Ports = []string{"5001:5001"}
	backend.Volumes = []string{volumeMark + ":/home/cfd/run"}
	backend.Command = []string{"/opt/cfd/bin/start-cfd-service.sh"}

	viz := newService("viz")
	viz.Image = "ghcr.io/equa/equa-cfd-viewer:beta"
	viz.Env = map[string]string{
		"CASE_ROOTS": "/home/cfd/run",
		"PORT":       "5003",
	}
	// No ports: reached through the frontend only.
	viz.Volumes = []string{volumeMark + ":/home/cfd/run:ro"}

	frontend := newService("frontend")
	frontend.Image = "ghcr.io/equa/cfd-frontend:beta"
	frontend.Env = map[string]string{
		"BACKEND_URL":    "http://cfd-api:5001",
		"FILESERVER_URL": "http://cfd-api:5001",
		"VIZ_URL":        "http://cfd-viz:5003",
	}
	frontend.Ports = []string{"8080:80"}

	return &stackConfig{
		Engine:   "podman",
		Net:      "cfd-net",
		Volume:   "cfd-home",
		Machine:  defaultMachine(),
		Services: []*service{backend, viz, frontend},
	}
}

// resolveStack merges the config's "containers" section over the defaults.
//
//	"containers": {
//	  "engine": "podman", "net": "cfd-net", "volume": "cfd-home",
//	  "backend":  {"enabled": true, "name": "cfd-api", "image": ..., "user": ...,
//	               "restart": ..., "env": {...}, "ports": [...], "volumes": [...],
//	               "args": [...], "command": [...]},
//	  "frontend": {...}, "viz": {...},
//	  "<other>":  {"image": ..., ...}   // a new service, named cfd-<other>
//	}
//
// "env" is merged per variable (null removes one); "ports", "volumes", "args"
// and "command" replace the default list; "user" or "restart" "" drops the
// flag. "{volume}" in a mount stands for the stack's volume. Unknown keys
// inside a service are errors, so a typo can't silently fall back to a
// default; a new service without an image is one too.
func resolveStack(cfg map[string]any) (*stackConfig, error) {
	st := defaultStack()
	raw, present := cfg["containers"]
	if !present || raw == nil {
		return st.finish()
	}
	sect, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("config: \"containers\" must be an object")
	}
	byKey := map[string]*service{}
	for _, s := range st.Services {
		byKey[s.Key] = s
	}
	for _, k := range sortedKeys(sect) {
		v := sect[k]
		switch k {
		case "machine":
			if err := mergeMachine(st.Machine, v); err != nil {
				return nil, err
			}
		case "engine", "net", "volume":
			s, ok := v.(string)
			if !ok || s == "" {
				return nil, fmt.Errorf("config: containers.%s must be a non-empty string", k)
			}
			switch k {
			case "engine":
				st.Engine = s
			case "net":
				st.Net = s
			case "volume":
				st.Volume = s
			}
		default:
			svc, known := byKey[k]
			if !known {
				// A service of the config's own, started after the built-in ones.
				svc = newService(k)
				st.Services = append(st.Services, svc)
				byKey[k] = svc
			}
			if err := mergeService(svc, v); err != nil {
				return nil, err
			}
			if !known && svc.Image == "" {
				return nil, fmt.Errorf("config: containers.%s is not a built-in service "+
					"(backend, frontend, viz), so it needs an \"image\"", k)
			}
		}
	}
	return st.finish()
}

// finish substitutes the volume name into the mounts and checks that no two
// services share a container name.
func (st *stackConfig) finish() (*stackConfig, error) {
	owner := map[string]string{}
	for _, s := range st.Services {
		for i, v := range s.Volumes {
			s.Volumes[i] = strings.ReplaceAll(v, volumeMark, st.Volume)
		}
		if other, dup := owner[s.Name]; dup {
			return nil, fmt.Errorf("config: containers.%s and containers.%s are both named %q",
				other, s.Key, s.Name)
		}
		owner[s.Name] = s.Key
	}
	return st, nil
}

// enabled lists the services `up` starts and `status` reports.
func (st *stackConfig) enabled() []*service {
	var out []*service
	for _, s := range st.Services {
		if s.Enabled {
			out = append(out, s)
		}
	}
	return out
}

func mergeService(svc *service, raw any) error {
	m, ok := raw.(map[string]any)
	if !ok {
		return fmt.Errorf("config: containers.%s must be an object", svc.Key)
	}
	for _, k := range sortedKeys(m) {
		v := m[k]
		where := "containers." + svc.Key + "." + k
		switch k {
		case "image", "name":
			s, ok := v.(string)
			if !ok || s == "" {
				return fmt.Errorf("config: %s must be a non-empty string", where)
			}
			if k == "image" {
				svc.Image = s
			} else {
				svc.Name = s
			}
		case "user", "restart":
			s, ok := v.(string) // "": no --user / --restart flag
			if !ok {
				return fmt.Errorf("config: %s must be a string", where)
			}
			if k == "user" {
				svc.User = s
			} else {
				svc.Restart = s
			}
		case "enabled":
			b, ok := v.(bool)
			if !ok {
				return fmt.Errorf("config: %s must be true or false", where)
			}
			svc.Enabled = b
		case "env":
			env, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("config: %s must be an object", where)
			}
			for name, val := range env {
				if val == nil {
					delete(svc.Env, name)
					continue
				}
				s, err := scalarString(val)
				if err != nil {
					return fmt.Errorf("config: %s.%s %v", where, name, err)
				}
				svc.Env[name] = s
			}
		case "ports", "volumes", "args", "command":
			list, err := stringList(v)
			if err != nil {
				return fmt.Errorf("config: %s %v", where, err)
			}
			switch k {
			case "ports":
				svc.Ports = list
			case "volumes":
				svc.Volumes = list
			case "args":
				svc.Args = list
			case "command":
				svc.Command = list
			}
		default:
			return fmt.Errorf("config: unknown key %s (expected enabled, name, image, user, "+
				"restart, env, ports, volumes, args or command)", where)
		}
	}
	return nil
}

func scalarString(v any) (string, error) {
	switch t := v.(type) {
	case string:
		return t, nil
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(t), nil
	}
	return "", errors.New("must be a string, number or boolean")
}

func stringList(v any) ([]string, error) {
	items, ok := v.([]any)
	if !ok {
		return nil, errors.New("must be a list of strings")
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		s, ok := it.(string)
		if !ok {
			return nil, errors.New("must be a list of strings")
		}
		out = append(out, s)
	}
	return out, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// runArgs is the `run` command line for one service (after the engine name).
func (st *stackConfig) runArgs(s *service) []string {
	args := []string{"run", "-d", "--name", s.Name, "--network", st.Net,
		"--label", stackLabel + "=" + st.Net}
	if s.Restart != "" {
		args = append(args, "--restart", s.Restart)
	}
	if s.User != "" {
		args = append(args, "--user", s.User)
	}
	for _, k := range sortedKeys(s.Env) {
		args = append(args, "-e", k+"="+s.Env[k])
	}
	for _, p := range s.Ports {
		args = append(args, "-p", p)
	}
	for _, v := range s.Volumes {
		args = append(args, "-v", v)
	}
	args = append(args, s.Args...)
	args = append(args, s.Image)
	return append(args, s.Command...)
}

// -- engine calls ------------------------------------------------------------ //

// engine runs the container CLI. Its output goes to stderr (stdout is reserved
// for our JSON); failures carry the tail of what it printed.
type engine struct{ bin string }

// errEngineMissing marks "the engine binary isn't installed", which needs a
// different hint than "installed but not answering".
var errEngineMissing = errors.New("not found on PATH")

func (e engine) run(args ...string) error {
	_, err := e.output(os.Stderr, args...)
	return err
}

// output runs the CLI and returns its stdout; stdout is also copied to echo
// (nil: not echoed). stderr always goes to ours.
func (e engine) output(echo io.Writer, args ...string) ([]byte, error) {
	var out, errBuf bytes.Buffer
	cmd := exec.Command(e.bin, args...)
	cmd.Stdout = &out
	if echo != nil {
		cmd.Stdout = io.MultiWriter(&out, echo)
	}
	cmd.Stderr = io.MultiWriter(&errBuf, os.Stderr)
	err := cmd.Run()
	if err == nil {
		return out.Bytes(), nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, fmt.Errorf("%s %w (install it, or set containers.engine in the config "+
			"to its full path)", e.bin, errEngineMissing)
	}
	msg := lastLine(errBuf.String())
	if msg == "" {
		msg = err.Error()
	}
	return nil, fmt.Errorf("%s %s: %s", e.bin, args[0], msg)
}

// exists reports whether `<kind> inspect name` succeeds (kind: container,
// network, volume). Uses inspect rather than podman's `exists` so docker works.
func (e engine) exists(kind, name string) bool {
	return exec.Command(e.bin, kind, "inspect", name).Run() == nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// preflight checks the engine answers at all, so a stopped podman machine
// (Windows/macOS) gets one clear error instead of a failure halfway through.
func (e engine) preflight() error {
	if _, err := e.output(nil, "version"); err != nil {
		if errors.Is(err, errEngineMissing) {
			return err
		}
		return fmt.Errorf("container engine not usable: %v (on Windows/macOS, is the podman "+
			"machine running? `podman machine start`)", err)
	}
	return nil
}

// -- commands ---------------------------------------------------------------- //

func runStack(configPath string, args []string) int {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, stackUsage)
		return emitErr("usage error: stack requires a subcommand: up, down, status, config " +
			"or machine")
	}
	sub, rest := args[0], args[1:]
	if sub == "-h" || sub == "--help" {
		fmt.Fprint(os.Stdout, stackUsage)
		return 0
	}
	if sub == "machine" {
		// Needs no running engine: a stopped machine is a normal state here.
		st, err := loadStack(configPath)
		if err != nil {
			return emitErr(err.Error())
		}
		return st.runMachine(rest)
	}
	pull := false
	bools := map[string]*bool{}
	if sub == "up" {
		bools["pull"] = &pull
	}
	pos, err := parseCmd(rest, bools, nil)
	if err != nil {
		return emitErr("usage error: " + err.Error())
	}
	if len(pos) != 0 {
		return emitErr("usage error: stack " + sub + " takes no positional arguments")
	}

	st, err := loadStack(configPath)
	if err != nil {
		return emitErr(err.Error())
	}
	if sub == "config" {
		return emitOK(st)
	}
	switch sub {
	case "up", "down", "status":
	default:
		return emitErr("usage error: unknown stack subcommand " + strconv.Quote(sub))
	}

	e := engine{bin: st.Engine}
	if err := e.preflight(); err != nil {
		return emitErr(err.Error())
	}
	switch sub {
	case "up":
		if err := st.up(e, pull); err != nil {
			return emitErr(err.Error())
		}
		return st.reportStatus(e)
	case "down":
		res, err := st.down(e)
		if err != nil {
			return emitErr(err.Error())
		}
		return emitOK(res)
	default: // status
		return st.reportStatus(e)
	}
}

func loadStack(configPath string) (*stackConfig, error) {
	cfg, _, err := readConfig(configPath)
	if err != nil {
		return nil, err
	}
	return resolveStack(cfg)
}

func (st *stackConfig) up(e engine, pull bool) error {
	if pull {
		for _, s := range st.enabled() {
			if err := e.run("pull", s.Image); err != nil {
				return err
			}
		}
	}
	if _, err := st.removeContainers(e); err != nil {
		return err
	}
	if !e.exists("network", st.Net) {
		if err := e.run("network", "create", st.Net); err != nil {
			return err
		}
	}
	if !e.exists("volume", st.Volume) {
		if err := e.run("volume", "create", st.Volume); err != nil {
			return err
		}
	}
	for _, s := range st.enabled() {
		// `run -d` prints the container id; keep it off our stdout.
		if err := e.run(st.runArgs(s)...); err != nil {
			return fmt.Errorf("starting %s: %v", s.Name, err)
		}
	}
	return nil
}

// removeContainers removes the stack's containers and returns their names:
// those the config names (disabled ones too), last started first, then any
// other container carrying the stack's label.
func (st *stackConfig) removeContainers(e engine) ([]string, error) {
	var names []string
	seen := map[string]bool{}
	for i := len(st.Services) - 1; i >= 0; i-- {
		name := st.Services[i].Name
		if e.exists("container", name) {
			names = append(names, name)
			seen[name] = true
		}
	}
	out, err := e.output(nil, "ps", "-a", "--filter", "label="+stackLabel+"="+st.Net,
		"--format", "{{.Names}}")
	if err != nil {
		return nil, err
	}
	for _, name := range strings.Fields(string(out)) {
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	removed := []string{}
	for _, name := range names {
		if err := e.run("rm", "-f", name); err != nil {
			return removed, err
		}
		removed = append(removed, name)
	}
	return removed, nil
}

// down is like compose down: containers and network go, the volume stays.
func (st *stackConfig) down(e engine) (map[string]any, error) {
	removed, err := st.removeContainers(e)
	if err != nil {
		return nil, err
	}
	netRemoved := false
	if e.exists("network", st.Net) {
		if err := e.run("network", "rm", st.Net); err != nil {
			return nil, err
		}
		netRemoved = true
	}
	return map[string]any{
		"removed":         removed,
		"network":         st.Net,
		"network_removed": netRemoved,
		"volume":          st.Volume,
	}, nil
}

type containerState struct {
	Service string   `json:"service"`
	Name    string   `json:"name"`
	State   string   `json:"state"` // engine's status, or "missing"
	ID      string   `json:"id,omitempty"`
	Image   string   `json:"image,omitempty"`
	Ports   []string `json:"ports"`
}

// status inspects each enabled service's container. The overall status is
// "running" (all of them), "stopped" (none, or no service enabled) or "partial".
func (st *stackConfig) status(e engine) map[string]any {
	services := st.enabled()
	states := make([]containerState, 0, len(services))
	running := 0
	for _, s := range services {
		cs := containerState{Service: s.Key, Name: s.Name, State: "missing", Ports: s.Ports}
		if out, err := exec.Command(e.bin, "container", "inspect", s.Name).Output(); err == nil {
			var info []struct {
				ID        string `json:"Id"`
				ImageName string `json:"ImageName"` // podman
				Config    struct {
					Image string `json:"Image"` // docker (podman has it too)
				} `json:"Config"`
				State struct {
					Status  string `json:"Status"`
					Running bool   `json:"Running"`
				} `json:"State"`
			}
			if json.Unmarshal(out, &info) == nil && len(info) == 1 {
				c := info[0]
				cs.State = c.State.Status
				if len(c.ID) > 12 {
					cs.ID = c.ID[:12]
				} else {
					cs.ID = c.ID
				}
				cs.Image = c.ImageName
				if cs.Image == "" {
					cs.Image = c.Config.Image
				}
				if c.State.Running {
					running++
				}
			}
		}
		states = append(states, cs)
	}
	overall := "partial"
	switch {
	case running == 0:
		overall = "stopped"
	case running == len(services):
		overall = "running"
	}
	res := map[string]any{
		"status":     overall,
		"network":    st.Net,
		"volume":     st.Volume,
		"containers": states,
	}
	// On Windows: is the podman machine still hardened? Doesn't affect ok.
	if m := st.machineSummary(e); m != nil {
		res["machine"] = m
	}
	return res
}

// reportStatus follows the client's outcome convention: exit 0 whenever the call
// worked, ok true only if every container is running.
func (st *stackConfig) reportStatus(e engine) int {
	res := st.status(e)
	if res["status"] == "running" {
		return emitOK(res)
	}
	return emitStatus(false, res)
}
