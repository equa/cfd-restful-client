package main

// `stack machine harden | status`: on Windows, podman runs its containers in a
// WSL2 distro (the podman machine). `harden` cuts that distro off from Windows
// by merging settings into its /etc/wsl.conf (by default: no Windows drive
// mounts, no starting Windows programs), keeping what podman wrote there
// itself (`[user] default=user`), and restarts the machine so they apply.
// `status` checks the live machine, not just the file. Recreating the machine
// (a Podman Desktop reset, `podman machine rm` + `init`) loses the settings,
// which is why `stack status` reports them too.
//
// This is no hard boundary: root in the distro can edit the file back. It
// stops casual and accidental access, and shows IT admins the intent.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
)

// hostOS is runtime.GOOS, a variable so tests can pretend to be Windows.
var hostOS = runtime.GOOS

type machineConfig struct {
	// Name is the podman machine; "" picks podman's default machine.
	Name string `json:"name"`
	// WSLConf is what `harden` enforces in /etc/wsl.conf: section -> key -> value.
	WSLConf map[string]map[string]string `json:"wsl_conf"`
}

func defaultMachine() *machineConfig {
	return &machineConfig{WSLConf: map[string]map[string]string{
		"automount": {"enabled": "false"},
		"interop":   {"enabled": "false", "appendWindowsPath": "false"},
	}}
}

// mergeMachine applies the config's "containers.machine":
//
//	"machine": {"name": "podman-machine-default",
//	            "wsl_conf": {"automount": {"enabled": false}, ...}}
//
// "wsl_conf" merges per key over the defaults; null drops a key (or a whole
// section) from what `harden` enforces.
func mergeMachine(m *machineConfig, raw any) error {
	obj, ok := raw.(map[string]any)
	if !ok {
		return errors.New("config: containers.machine must be an object")
	}
	for _, k := range sortedKeys(obj) {
		v := obj[k]
		where := "containers.machine." + k
		switch k {
		case "name":
			s, ok := v.(string)
			if !ok || s == "" {
				return fmt.Errorf("config: %s must be a non-empty string", where)
			}
			m.Name = s
		case "wsl_conf":
			secs, ok := v.(map[string]any)
			if !ok {
				return fmt.Errorf("config: %s must be an object", where)
			}
			for _, sec := range sortedKeys(secs) {
				if secs[sec] == nil {
					delete(m.WSLConf, sec)
					continue
				}
				keys, ok := secs[sec].(map[string]any)
				if !ok {
					return fmt.Errorf("config: %s.%s must be an object or null", where, sec)
				}
				if m.WSLConf[sec] == nil {
					m.WSLConf[sec] = map[string]string{}
				}
				for _, key := range sortedKeys(keys) {
					if keys[key] == nil {
						delete(m.WSLConf[sec], key)
						continue
					}
					s, err := scalarString(keys[key])
					if err != nil {
						return fmt.Errorf("config: %s.%s.%s %v", where, sec, key, err)
					}
					m.WSLConf[sec][key] = s
				}
				if len(m.WSLConf[sec]) == 0 {
					delete(m.WSLConf, sec)
				}
			}
		default:
			return fmt.Errorf("config: unknown key %s (expected name or wsl_conf)", where)
		}
	}
	return nil
}

// -- wsl.conf ----------------------------------------------------------------- //

var (
	iniSection = regexp.MustCompile(`^\s*\[([^\]]+)\]\s*$`)
	iniKey     = regexp.MustCompile(`^\s*([^#;=\s][^=]*?)\s*=\s*(.*?)\s*$`)
)

// mergeWSLConf sets want's keys in conf and keeps everything else: other
// keys, comments and order. A key already present gets its value replaced in
// place, a missing one goes at the end of its section, a missing section at
// the end of the file. changed reports whether any setting differed (values
// compare case-insensitively, so "False" counts as "false").
func mergeWSLConf(conf string, want map[string]map[string]string) (string, bool) {
	conf = strings.ReplaceAll(conf, "\r\n", "\n")
	lines := strings.Split(strings.TrimRight(conf, "\n"), "\n")
	if len(lines) == 1 && strings.TrimSpace(lines[0]) == "" {
		lines = nil
	}

	type wanted struct{ key, val string }
	wantLower := map[string]map[string]wanted{}
	for sec, keys := range want {
		wl := map[string]wanted{}
		for k, v := range keys {
			wl[strings.ToLower(k)] = wanted{k, v}
		}
		wantLower[strings.ToLower(sec)] = wl
	}

	changed := false
	seen := map[string]map[string]bool{}
	lastLine := map[string]int{} // section -> index of its last non-blank line
	cur := ""
	for i, l := range lines {
		if m := iniSection.FindStringSubmatch(l); m != nil {
			cur = strings.ToLower(strings.TrimSpace(m[1]))
			lastLine[cur] = i
			continue
		}
		if cur == "" {
			continue
		}
		if strings.TrimSpace(l) != "" {
			lastLine[cur] = i
		}
		m := iniKey.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		w, ok := wantLower[cur][strings.ToLower(m[1])]
		if !ok {
			continue
		}
		if seen[cur] == nil {
			seen[cur] = map[string]bool{}
		}
		seen[cur][strings.ToLower(m[1])] = true
		if !strings.EqualFold(m[2], w.val) {
			lines[i] = m[1] + "=" + w.val
			changed = true
		}
	}

	insertAfter := map[int][]string{}
	var appended []string
	for _, sec := range sortedKeys(wantLower) {
		var missing []string
		for _, lk := range sortedKeys(wantLower[sec]) {
			if !seen[sec][lk] {
				w := wantLower[sec][lk]
				missing = append(missing, w.key+"="+w.val)
			}
		}
		if len(missing) == 0 {
			continue
		}
		changed = true
		if at, ok := lastLine[sec]; ok {
			insertAfter[at] = append(insertAfter[at], missing...)
			continue
		}
		if len(lines) > 0 || len(appended) > 0 {
			appended = append(appended, "")
		}
		appended = append(appended, "["+sec+"]")
		appended = append(appended, missing...)
	}

	var out []string
	for i, l := range lines {
		out = append(out, l)
		out = append(out, insertAfter[i]...)
	}
	out = append(out, appended...)
	return strings.Join(out, "\n") + "\n", changed
}

// confMissing lists the wanted settings conf doesn't have, as "section.key".
func confMissing(conf string, want map[string]map[string]string) []string {
	have := map[string]string{}
	cur := ""
	for _, l := range strings.Split(strings.ReplaceAll(conf, "\r\n", "\n"), "\n") {
		if m := iniSection.FindStringSubmatch(l); m != nil {
			cur = strings.ToLower(strings.TrimSpace(m[1]))
			continue
		}
		if m := iniKey.FindStringSubmatch(l); m != nil && cur != "" {
			have[cur+"."+strings.ToLower(m[1])] = m[2] // the last one wins, as in WSL
		}
	}
	missing := []string{}
	for _, sec := range sortedKeys(want) {
		for _, k := range sortedKeys(want[sec]) {
			v, ok := have[strings.ToLower(sec)+"."+strings.ToLower(k)]
			if !ok || !strings.EqualFold(v, want[sec][k]) {
				missing = append(missing, sec+"."+k)
			}
		}
	}
	return missing
}

// -- the machine --------------------------------------------------------------- //

type podmanMachine struct {
	Name    string `json:"Name"`
	Default bool   `json:"Default"`
	Running bool   `json:"Running"`
	VMType  string `json:"VMType"`
}

// pickMachine chooses the named machine, else podman's default one, else the
// only one. A machine that isn't a WSL one is an error: it has no wsl.conf.
func pickMachine(list []podmanMachine, name string) (podmanMachine, error) {
	for i := range list {
		list[i].Name = strings.TrimSuffix(list[i].Name, "*") // the default's marker
	}
	var found *podmanMachine
	switch {
	case name != "":
		for i := range list {
			if list[i].Name == name {
				found = &list[i]
			}
		}
		if found == nil {
			return podmanMachine{}, fmt.Errorf("no podman machine named %q", name)
		}
	case len(list) == 0:
		return podmanMachine{}, errors.New("no podman machine found: create one with " +
			"`podman machine init` (or in Podman Desktop)")
	default:
		for i := range list {
			if list[i].Default {
				found = &list[i]
			}
		}
		if found == nil && len(list) == 1 {
			found = &list[0]
		}
		if found == nil {
			return podmanMachine{}, errors.New("several podman machines and none is the " +
				"default: set containers.machine.name in the config")
		}
	}
	if found.VMType != "" && !strings.EqualFold(found.VMType, "wsl") {
		return podmanMachine{}, fmt.Errorf("podman machine %q is a %s machine; only WSL "+
			"machines can be hardened", found.Name, found.VMType)
	}
	return *found, nil
}

func (e engine) machine(name string) (podmanMachine, error) {
	out, err := e.output(nil, "machine", "list", "--format", "json")
	if err != nil {
		return podmanMachine{}, err
	}
	var list []podmanMachine
	if err := json.Unmarshal(out, &list); err != nil {
		return podmanMachine{}, fmt.Errorf("cannot read `%s machine list`: %v", e.bin, err)
	}
	return pickMachine(list, name)
}

// wslDistro is the WSL distro podman keeps a machine in: the machine's own
// name if it starts with "podman" (as podman-machine-default does), else
// "podman-<name>".
func wslDistro(machine string) string {
	if strings.HasPrefix(machine, "podman") {
		return machine
	}
	return "podman-" + machine
}

// wslRun runs wsl.exe. A Linux command's output passes through as is, but
// wsl.exe's own messages are UTF-16, hence decodeWSL for errors.
func wslRun(stdin []byte, args ...string) ([]byte, error) {
	var out, errBuf bytes.Buffer
	cmd := exec.Command("wsl.exe", args...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	cmd.Stdout = &out
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		msg := lastLine(decodeWSL(errBuf.Bytes()))
		if msg == "" {
			msg = lastLine(decodeWSL(out.Bytes()))
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("wsl %s: %s", strings.Join(args, " "), msg)
	}
	return out.Bytes(), nil
}

// decodeWSL makes wsl.exe's UTF-16LE messages readable (ASCII is enough for
// an error line): drop the NUL bytes.
func decodeWSL(b []byte) string {
	return strings.TrimSpace(string(bytes.ReplaceAll(b, []byte{0}, nil)))
}

func wslRoot(distro string, stdin []byte, script string) ([]byte, error) {
	return wslRun(stdin, "-d", distro, "-u", "root", "--exec", "sh", "-c", script)
}

// probeScript prints what machineCheck needs in one call: the mounts, the
// state of WSL's interop handlers, and wsl.conf.
const probeScript = `cat /proc/mounts
echo '--- interop'
for f in /proc/sys/fs/binfmt_misc/WSLInterop*; do [ -e "$f" ] && head -n1 "$f"; done
echo '--- conf'
cat /etc/wsl.conf 2>/dev/null
true`

type machineCheck struct {
	Machine  string `json:"machine"`
	Distro   string `json:"distro"`
	Running  bool   `json:"running"`
	Hardened bool   `json:"hardened"`
	// The rest is only filled in for a running machine.
	ConfMissing   []string `json:"conf_missing"`   // wanted settings not in wsl.conf
	WindowsMounts []string `json:"windows_mounts"` // mounted Windows drives
	Interop       bool     `json:"interop"`        // Windows programs can be started
}

// parseProbe fills in a check from probeScript's output. Windows drives show
// up as drvfs mounts (type drvfs, or 9p with aname=drvfs); interop is on while
// a WSLInterop handler is enabled.
func parseProbe(c *machineCheck, out string, want map[string]map[string]string) {
	mounts, rest, _ := strings.Cut(strings.ReplaceAll(out, "\r\n", "\n"), "--- interop\n")
	interop, conf, _ := strings.Cut(rest, "--- conf\n")
	c.WindowsMounts = []string{}
	for _, l := range strings.Split(mounts, "\n") {
		f := strings.Fields(l)
		if len(f) >= 4 && (f[2] == "drvfs" || (f[2] == "9p" && strings.Contains(f[3], "aname=drvfs"))) {
			c.WindowsMounts = append(c.WindowsMounts, f[1])
		}
	}
	c.Interop = false
	for _, l := range strings.Split(interop, "\n") {
		if strings.TrimSpace(l) == "enabled" {
			c.Interop = true
		}
	}
	c.ConfMissing = confMissing(conf, want)

	c.Hardened = len(c.ConfMissing) == 0
	if strings.EqualFold(want["automount"]["enabled"], "false") && len(c.WindowsMounts) > 0 {
		c.Hardened = false
	}
	if strings.EqualFold(want["interop"]["enabled"], "false") && c.Interop {
		c.Hardened = false
	}
}

// check inspects the machine. A stopped one is left alone (touching its
// distro would start it behind podman's back): Running false, Hardened false.
func (st *stackConfig) checkMachine(e engine) (*machineCheck, error) {
	m, err := e.machine(st.Machine.Name)
	if err != nil {
		return nil, err
	}
	c := &machineCheck{Machine: m.Name, Distro: wslDistro(m.Name), Running: m.Running}
	if !m.Running {
		return c, nil
	}
	out, err := wslRoot(c.Distro, nil, probeScript)
	if err != nil {
		return nil, err
	}
	parseProbe(c, string(out), st.Machine.WSLConf)
	return c, nil
}

// hardenMachine merges the settings into wsl.conf and, if that changed it,
// restarts the machine so they apply. A machine that was stopped stays
// stopped (its distro is shut down again after the edit).
func (st *stackConfig) hardenMachine(e engine) (map[string]any, *machineCheck, error) {
	m, err := e.machine(st.Machine.Name)
	if err != nil {
		return nil, nil, err
	}
	distro := wslDistro(m.Name)
	out, err := wslRoot(distro, nil, "cat /etc/wsl.conf 2>/dev/null; true")
	if err != nil {
		return nil, nil, err
	}
	merged, changed := mergeWSLConf(string(out), st.Machine.WSLConf)
	if changed {
		// Write a copy, then rename: a failed write never leaves half a file.
		_, err := wslRoot(distro, []byte(merged),
			"cat > /etc/wsl.conf.cfd-new && mv /etc/wsl.conf.cfd-new /etc/wsl.conf")
		if err != nil {
			return nil, nil, err
		}
	}
	restarted := false
	if changed || !m.Running {
		if m.Running {
			if err := e.run("machine", "stop", m.Name); err != nil {
				return nil, nil, err
			}
		}
		// wsl.conf is read when the distro starts; make sure it isn't running.
		if _, err := wslRun(nil, "--terminate", distro); err != nil {
			fmt.Fprintln(os.Stderr, err) // already stopped is fine
		}
		if m.Running {
			if err := e.run("machine", "start", m.Name); err != nil {
				return nil, nil, err
			}
			restarted = true
		}
	}
	res := map[string]any{"machine": m.Name, "distro": distro, "changed": changed,
		"restarted": restarted, "wsl_conf": merged}
	if !m.Running {
		return res, nil, nil
	}
	c, err := st.checkMachine(e)
	if err != nil {
		return nil, nil, err
	}
	res["check"] = c
	return res, c, nil
}

// runMachine handles `stack machine <harden|status>`.
func (st *stackConfig) runMachine(args []string) int {
	if len(args) != 1 || (args[0] != "harden" && args[0] != "status") {
		return emitErr("usage error: stack machine requires harden or status")
	}
	if hostOS != "windows" {
		return emitErr("stack machine: only for podman on Windows, where the containers " +
			"run in a WSL distro")
	}
	e := engine{bin: st.Engine}
	if args[0] == "status" {
		c, err := st.checkMachine(e)
		if err != nil {
			return emitErr(err.Error())
		}
		return emitStatus(c.Hardened, c)
	}
	res, c, err := st.hardenMachine(e)
	if err != nil {
		return emitErr(err.Error())
	}
	// A stopped machine can't be verified: the edit is done, ok stays false.
	return emitStatus(c != nil && c.Hardened, res)
}

// machineSummary is the "machine" field of `stack status` on Windows: whether
// the machine is still hardened (a recreated one isn't). Best effort: an
// error is reported in the field, never as the call's failure.
func (st *stackConfig) machineSummary(e engine) any {
	if hostOS != "windows" {
		return nil
	}
	c, err := st.checkMachine(e)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return c
}
