package main

import (
	"reflect"
	"strings"
	"testing"
)

var hardenDefaults = defaultMachine().WSLConf

func TestMergeWSLConfPodmansFile(t *testing.T) {
	// What podman writes when it creates the machine.
	got, changed := mergeWSLConf("[user]\ndefault=user\n", hardenDefaults)
	want := "[user]\ndefault=user\n\n[automount]\nenabled=false\n\n" +
		"[interop]\nappendWindowsPath=false\nenabled=false\n"
	if !changed || got != want {
		t.Errorf("changed=%v\n got %q\nwant %q", changed, got, want)
	}
	// Running it again changes nothing.
	again, changed := mergeWSLConf(got, hardenDefaults)
	if changed || again != got {
		t.Errorf("second merge: changed=%v\n%q", changed, again)
	}
	if m := confMissing(got, hardenDefaults); len(m) != 0 {
		t.Errorf("confMissing after merge = %v", m)
	}
}

func TestMergeWSLConfInPlace(t *testing.T) {
	conf := "# podman\r\n[user]\r\ndefault=user\r\n\r\n[Interop]\r\nenabled = True\r\n" +
		"\r\n[boot]\r\nsystemd=true\r\n"
	got, changed := mergeWSLConf(conf, hardenDefaults)
	want := "# podman\n[user]\ndefault=user\n\n[Interop]\nenabled=false\nappendWindowsPath=false\n" +
		"\n[boot]\nsystemd=true\n\n[automount]\nenabled=false\n"
	if !changed || got != want {
		t.Errorf("changed=%v\n got %q\nwant %q", changed, got, want)
	}
	// Case-insensitive values: "False" is already right.
	if _, changed := mergeWSLConf("[automount]\nenabled=False\n",
		map[string]map[string]string{"automount": {"enabled": "false"}}); changed {
		t.Error("False vs false should not count as a change")
	}
}

func TestMergeWSLConfEmpty(t *testing.T) {
	got, changed := mergeWSLConf("", map[string]map[string]string{"automount": {"enabled": "false"}})
	if !changed || got != "[automount]\nenabled=false\n" {
		t.Errorf("changed=%v %q", changed, got)
	}
}

func TestConfMissing(t *testing.T) {
	got := confMissing("[user]\ndefault=user\n[interop]\nenabled=true\nenabled=false\n", hardenDefaults)
	// The last enabled= wins, as in WSL.
	if !reflect.DeepEqual(got, []string{"automount.enabled", "interop.appendWindowsPath"}) {
		t.Errorf("confMissing = %v", got)
	}
}

func TestParseProbe(t *testing.T) {
	hardened := "none /usr/lib/wsl/drivers 9p ro,aname=drivers 0 0\n" +
		"/dev/sdc / ext4 rw 0 0\n--- interop\n--- conf\n" +
		"[user]\ndefault=user\n[automount]\nenabled=false\n[interop]\nenabled=false\nappendWindowsPath=false\n"
	c := &machineCheck{}
	parseProbe(c, hardened, hardenDefaults)
	if !c.Hardened || len(c.WindowsMounts) != 0 || c.Interop || len(c.ConfMissing) != 0 {
		t.Errorf("hardened machine: %+v", c)
	}

	open := "C:\\134 /mnt/c 9p rw,aname=drvfs;path=C:\\;uid=1000 0 0\n" +
		"D: /mnt/d drvfs rw 0 0\n--- interop\nenabled\n--- conf\n[user]\ndefault=user\n"
	c = &machineCheck{}
	parseProbe(c, open, hardenDefaults)
	if c.Hardened || !c.Interop || !reflect.DeepEqual(c.WindowsMounts, []string{"/mnt/c", "/mnt/d"}) ||
		len(c.ConfMissing) != 3 {
		t.Errorf("open machine: %+v", c)
	}

	// The file is right but the machine wasn't restarted: still mounted.
	stale := "C:\\134 /mnt/c 9p rw,aname=drvfs 0 0\n--- interop\ndisabled\n--- conf\n" +
		"[automount]\nenabled=false\n[interop]\nenabled=false\nappendWindowsPath=false\n"
	c = &machineCheck{}
	parseProbe(c, stale, hardenDefaults)
	if c.Hardened || c.Interop || len(c.ConfMissing) != 0 {
		t.Errorf("not restarted: %+v", c)
	}
}

func TestPickMachine(t *testing.T) {
	list := func() []podmanMachine {
		return []podmanMachine{
			{Name: "other", VMType: "wsl"},
			{Name: "podman-machine-default*", Default: true, Running: true, VMType: "wsl"},
		}
	}
	m, err := pickMachine(list(), "")
	if err != nil || m.Name != "podman-machine-default" || !m.Running {
		t.Errorf("default: %+v %v", m, err)
	}
	if m, err := pickMachine(list(), "other"); err != nil || m.Name != "other" {
		t.Errorf("by name: %+v %v", m, err)
	}
	for _, c := range []struct {
		list []podmanMachine
		name string
		want string
	}{
		{list(), "nosuch", "no podman machine named"},
		{nil, "", "no podman machine found"},
		{[]podmanMachine{{Name: "a"}, {Name: "b"}}, "", "none is the default"},
		{[]podmanMachine{{Name: "h", VMType: "hyperv"}}, "", "only WSL machines"},
	} {
		if _, err := pickMachine(c.list, c.name); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v %q: got %v, want %q", c.list, c.name, err, c.want)
		}
	}
}

func TestWSLDistro(t *testing.T) {
	if d := wslDistro("podman-machine-default"); d != "podman-machine-default" {
		t.Error(d)
	}
	if d := wslDistro("cfd"); d != "podman-cfd" {
		t.Error(d)
	}
}

func TestResolveStackMachine(t *testing.T) {
	st, err := resolveStack(mustCfg(t, `{"containers": {"machine": {
		"name": "cfd",
		"wsl_conf": {"interop": {"appendWindowsPath": null}, "automount": {"mountFsTab": false}}
	}}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]map[string]string{
		"automount": {"enabled": "false", "mountFsTab": "false"},
		"interop":   {"enabled": "false"},
	}
	if st.Machine.Name != "cfd" || !reflect.DeepEqual(st.Machine.WSLConf, want) {
		t.Errorf("machine = %+v", st.Machine)
	}
	// "machine" is not a service.
	if svc(st, "machine") != nil {
		t.Error("machine became a service")
	}
	if _, err := resolveStack(mustCfg(t, `{"containers": {"machine": {"nmae": "x"}}}`)); err == nil {
		t.Error("typo in containers.machine should be an error")
	}
}

func TestMachineSummaryOnlyOnWindows(t *testing.T) {
	st, _ := resolveStack(map[string]any{})
	old := hostOS
	defer func() { hostOS = old }()
	hostOS = "linux"
	if st.machineSummary(engine{bin: "podman"}) != nil {
		t.Error("no machine field outside Windows")
	}
}
