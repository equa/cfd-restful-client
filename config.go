package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const configBasename = "cfd_client_config.json"

// configDirName is our subdirectory inside the per-user config directory.
const configDirName = "ice-cfd"

// userConfigDir returns the per-user config directory holding configDirName:
// %LOCALAPPDATA% on Windows, $XDG_CONFIG_HOME (default ~/.config) elsewhere.
// Returns "" when the environment gives us nothing to go on.
func userConfigDir() string {
	if runtime.GOOS == "windows" {
		return os.Getenv("LOCALAPPDATA")
	}
	if dir := os.Getenv("XDG_CONFIG_HOME"); dir != "" {
		return dir
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".config")
	}
	return ""
}

// findConfig locates the config file: explicit path, then $CFD_CLIENT_CONFIG,
// then the per-user config dir (see userConfigDir), then next to the
// executable, then CWD. Returns "" if none exists.
func findConfig(explicit string) string {
	var candidates []string
	if explicit != "" {
		candidates = append(candidates, explicit)
	}
	if env := os.Getenv("CFD_CLIENT_CONFIG"); env != "" {
		candidates = append(candidates, env)
	}
	if dir := userConfigDir(); dir != "" {
		candidates = append(candidates, filepath.Join(dir, configDirName, configBasename))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), configBasename))
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, filepath.Join(cwd, configBasename))
	}
	for _, c := range candidates {
		if fi, err := os.Stat(c); err == nil && !fi.IsDir() {
			return c
		}
	}
	return ""
}

// loadConfig resolves the backend to use from the JSON config file, working on
// generic maps just like the Python original so the `config` dump and the
// selection rules match exactly. Returns the chosen backend map, tagged with
// the resolved "backend" name and with server_url applied from the override.
func loadConfig(explicit, serverURLOverride, host string) (map[string]any, error) {
	cfg, path, err := readConfig(explicit)
	if err != nil {
		return nil, err
	}

	backends, _ := cfg["backends"].(map[string]any)
	hostTag := host
	if hostTag == "" {
		hostTag, _ = cfg["default_backend"].(string)
	}

	var backend map[string]any
	if be, ok := backends[hostTag].(map[string]any); ok && hostTag != "" {
		backend = map[string]any{}
		for k, v := range be {
			backend[k] = v
		}
	} else if serverURLOverride != "" {
		// No resolvable backend, but an explicit URL was given -- run with it.
		backend = map[string]any{}
	} else if hostTag != "" {
		avail := backendNames(backends)
		return nil, fmt.Errorf(
			"unknown backend '%s': not in the config's backends (%s); "+
				"pass --host <tag> or --server-url", hostTag, avail)
	} else {
		loc := path
		if loc == "" {
			loc = configBasename
		}
		return nil, fmt.Errorf(
			"no backend selected: set 'default_backend' in the config, or pass "+
				"--host <tag> or --server-url (%s)", loc)
	}

	if serverURLOverride != "" {
		backend["server_url"] = serverURLOverride
	}
	if s, _ := backend["server_url"].(string); s == "" {
		return nil, fmt.Errorf("backend '%s' has no 'server_url'", hostTag)
	}
	backend["backend"] = hostTag
	return backend, nil
}

// readConfig parses the config file findConfig locates, as a generic map, and
// returns it with its path. No file is not an error: an empty map and "" path.
func readConfig(explicit string) (map[string]any, string, error) {
	cfg := map[string]any{}
	path := findConfig(explicit)
	if path == "" {
		return cfg, "", nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, path, fmt.Errorf("cannot read config %s: %v", path, err)
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, path, fmt.Errorf("cannot read config %s: %v", path, err)
	}
	return cfg, path, nil
}

func backendNames(backends map[string]any) string {
	if len(backends) == 0 {
		return "(none)"
	}
	names := make([]string, 0, len(backends))
	for k := range backends {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
