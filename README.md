# cfd-client — IDA ICE ↔ CFD backend client

`cfd-client` moves CFD case data between IDA ICE and the EQUA **cfd-backend**.
IDA ICE (whose Lisp has no general HTTP client) calls it as a subprocess. It is
a single **static, dependency-free** executable (Go) that targets the
file-server endpoints under `/api/rw` plus a few case endpoints, and reads the
server URL from a JSON config file so the same binary works locally or against a
remote server.

It's compiled rather than scripted for **startup latency**: IDA ICE invokes the
client once per backend interaction, and the binary starts in ~2 ms versus the
~100–200 ms an interpreter would cost — a gap that is largest on Windows.

> These files are synced into the IDA ICE (Windows) application source tree;
> ship the built binary (and `cfd_client_config.json`) alongside the app.

## Build

Needs only the Go toolchain — no C compiler, and cross-compiling needs no target
machine:

```
make build      # native binary: ./cfd-client
make dist       # dist/cfd-client.exe (Windows) + dist/cfd-client-linux-amd64
```

Both `dist` targets are static (`CGO_ENABLED=0`) and stripped (~5.7 MB). Other
platforms are one `GOOS`/`GOARCH` away, e.g.
`GOOS=linux GOARCH=arm64 go build -o cfd-client .`.

On Windows without `make`, use the PowerShell script — it builds
`cfd-client.exe` and smoke-tests it (--help, config, and the error contract):

```powershell
./build.ps1
```

Everything below uses `cfd-client`; on Windows it is `cfd-client.exe`.

## Configuration

`cfd_client_config.json`, searched in this order: `--config <path>`, the
`CFD_CLIENT_CONFIG` env var, the per-user config dir
(`%LOCALAPPDATA%\ice-cfd\` on Windows, `$XDG_CONFIG_HOME/ice-cfd/` —
default `~/.config/ice-cfd/` — elsewhere), next to the executable, then the
current dir.

The config holds one or more **named backends**; `--host <tag>` selects one,
otherwise `default_backend` is used. The optional `containers` section
configures the local container stack (see [Local stack](#local-stack-stack));
other top-level keys are ignored by this tool.

```json
{
    "default_backend": "vmhost",
    "backends": {
        "vmhost": {
            "server_url":   "http://192.168.122.1:5001",
            "frontend_url": null,
            "timeout":      600,
            "verify_tls":   true
        },
        "wsl":    { "server_url": "http://localhost:5001" },
        "server": { "server_url": "http://10.228.20.136:5001" }
    }
}
```

Per-backend keys:

- `server_url` — base URL of the server that serves `/api/rw` (a bare
  `host:port` is assumed to be `http://`). All-in-one deployments use port 5001;
  a standalone file server uses 5002.
- `frontend_url` — the cfd-frontend to open in a browser; defaults to `server_url`.
- `timeout` — seconds per request (case zips can be large — keep it generous).
- `verify_tls` — set `false` only for an internal server with a self-signed cert.

Selection:

- `--host <tag>` picks a backend from `backends`; omit it to use `default_backend`.
- `--server-url <url>` overrides the resolved backend's `server_url` for a one-off
  call (and lets the client run even without a matching backend entry).
- `config` dumps the resolved backend (handy to confirm which host is active):
  `cfd-client --host server config`.

## CLI

Every command prints **one JSON object** to stdout and sets the exit code
(`0` success, `1` failure), so Lisp can both branch on the code and parse the
result (the exception is `--progress`, which prepends `{"progress": …}` lines —
see below; the last line is still this result object). All human/diagnostic text
goes to stderr, so stdout can be parsed as JSON unconditionally:

```jsonc
{"ok": true,  "exit": 0, "result": { ... }}
{"ok": false, "exit": 1, "error": "download: not found on server: abc.zip"}
```

Global flags (before the command): `--config <path>`, `--host <tag>`,
`--server-url <url>`, `--progress`.

**Missing items read consistently.** A lookup for something that isn't there —
`ls <path>`, or `ls-fs`/`ls-wd` with a name — succeeds with an **empty result**
(`{"ok": true, "exit": 0, "result": {}}`), not an error: the query ran, the
answer is "nothing there". Genuine failures (server unreachable, 5xx, a bad
request) still exit 1. (`exists` is the boolean form of the same idea.)

```sh
cfd-client [--host TAG] upload    <local_path> [--name REMOTE]  # file, or dir (zipped)
cfd-client [--host TAG] download  <remote_name> <local_dest>    # dest file or dir
cfd-client [--host TAG] ls        <PATH>   # any path under CFD_HOME (/api/ls): dir contents, or a file
cfd-client [--host TAG] ls-fs     [NAME]   # transfer area (/api/rw): all files, or one file's info
cfd-client [--host TAG] ls-wd     [CASE]   # working dirs: all cases, or one case's contents
cfd-client [--host TAG] metadata  <CASE>   # full case metadata (IDA fields + case_info: time, ncells)
cfd-client [--host TAG] newest    <STEM>   # info of newest transfer-area file sharing a stem
cfd-client [--host TAG] exists    <remote_name>
cfd-client [--host TAG] rm        <remote_name>
cfd-client [--host TAG] upstage   <remote_name> [--wd <name-or-path>]  # stage server-side
cfd-client [--host TAG] ensure    <case-id> [--force]  # resume: ensure staged (least work)
cfd-client [--host TAG] save      <case-id> [--since MTIME]  # save: newest archive to download
cfd-client [--host TAG] downstage <case_path>                          # pack + publish for download
cfd-client [--host TAG] url       [--open]  # print / open the cfd-frontend
cfd-client [--host TAG] config              # dump the resolved backend config
cfd-client [--host TAG] cleanup             # server purges old files
cfd-client stack up [--pull] | down | status | config | machine harden|status   # see below
```

Example round trip (upload a case, stage it, run it, fetch results):

```sh
cfd-client upload    C:\ida\mycase --name 3f9c-case.zip  # zips the dir
cfd-client upstage   3f9c-case.zip --wd 3f9c-case        # unpack server-side
#   ... run setup/mesh/solve via the backend's other /api/* endpoints ...
cfd-client downstage 3f9c-case                           # pack + publish
cfd-client download  3f9c-case.downstage C:\ida\results\ # fetch the result
```

`upstage` tells the backend to fetch the already-uploaded file and unpack it into
a working directory `--wd` (name or path-like string, under the server's
CFD_HOME; defaults to the remote name's stem). The file's URL is inferred from
`remote_name` and this client's `server_url` (`<server_url>/api/rw/<remote_name>`).
It is sent as a POST so the reply is always JSON (a GET would redirect to the
cockpit page). The backend starts the unpack as a background job and replies
`{"status": "started", "case_path": ...}` — it does not wait for completion.

> **`server_url` must be reachable *from the backend*, not just from you.**
> upstage hands the backend that URL to fetch, so it has to resolve from inside
> the backend as well. A browser-style `http://localhost:8080` is the classic
> trap: `localhost` inside the backend container is the container itself, and
> `:8080` is the nginx port, which isn't open there — the fetch fails with
> "backend could not reach the uploaded file". Use an address that works from
> both sides — the host's LAN/bridge IP (e.g. `http://192.168.122.1:8080`), or
> the backend's own service port (`:5001`) when the client runs on the host. A
> plain `upload`/`download`/`ls` is unaffected (only the client talks to the
> server); it's specifically upstage's backend-initiated fetch that needs this.

`ensure` is the **resume** entry point: it makes a case usable on the backend
with the least work, so you don't re-upload what the server already has. The
backend replies (as `result`):
- `{"status": "ready", "state": ...}` — already staged, or just staged from the
  file server (no upload); open the SPA.
- `{"status": "need_upload"}` — the server has nothing for this case; `upload`
  it, then call `ensure` again.

The backend finds the case on the file server itself (it knows its own file
server), so — unlike `upstage` — you pass **no URL**, only the case-id, and the
reachability caveat above doesn't apply. `--force` re-stages from the file-server
upload even when a copy is already staged (a clean replace) — for when you know a
*different* backend holds the newer copy and this one's is stale; you own that
call. A typical resume is one call: `cfd-client ensure <case-id>` → if
`need_upload`, `upload` then `ensure` again.

`save` is the **save** entry point — the mirror of `ensure`. It answers "do you
have anything newer than this for me?" doing the least work, so IDA doesn't force
a needless re-publish. Pass `--since <mtime>` (the archive mtime you recorded on
the last save; omit it the first time). The backend replies (as `result`):
- `{"status": "up_to_date"}` — the staged case hasn't advanced past `--since`;
  keep your local save.
- `{"status": "ready", "name": ..., "url": ..., "mtime": ..., "published": ...}`
  — the newest archive to download: an existing `<case>.downstage` reused, or a
  freshly published one (`published` says which). Record `mtime` and pass it back
  as `--since` next time, then `download` the `name`.

Like `ensure`, you pass only the case-id — the backend publishes to and looks in
its own file store. It republishes only when the staged case is newer than any
existing archive ("when in doubt, downstage").

`downstage` is the reverse: it packs the processed case at `case_path`
(reconstruct + zip) and publishes it to the server's file store as
`<name>.downstage` — the `.downstage` suffix marks a processed case, distinct
from an uploaded one. It runs **synchronously** and replies
`{"status": "published", "name": "<case>.downstage", "url": ...}`; download that
`name` to retrieve the result. The publish target is derived from the request
host, so in an all-in-one deployment the backend uploads to its own `/api/rw`.

### Progress reporting (`--progress`)

Case zips can be large, so `upload` and `download` can stream progress for a
progress bar. With `--progress`, they print throttled **`{"progress": <pct>}`**
lines to stdout *before* the single terminal result line (the output becomes
newline-delimited JSON):

```jsonc
{"progress": 0}
{"progress": 5}
   ...
{"progress": 100}
{"ok": true, "exit": 0, "result": { ... }}   // always the last line
```

Percent is emitted in steps of ~5 % (never the same value twice, always a final
`100`), then the outcome. A reader treats a line containing `"progress"` as a
bar update and the line containing `"ok"` as the final result. Without
`--progress` the tool prints the single result object, so the flag is a no-op for
every other command.

## Local stack (`stack`)

`cfd-client stack` runs the cfd containers on this machine with plain
`podman` — no compose tool needed. It starts what cfd-backend's `compose.yml`
does, minus the standalone file server: `cfd-api` serves files itself.

```sh
cfd-client stack up [--pull]   # (re)create the containers; --pull fetches images first
cfd-client stack down          # remove the containers and the network; keep the volume
cfd-client stack status        # state of each container
cfd-client stack config        # dump the resolved container settings
cfd-client stack machine harden   # Windows: cut the podman machine off from Windows
cfd-client stack machine status   # Windows: check that it still is
```

| Service    | Container      | Default image                                 | Ports       |
|------------|----------------|-----------------------------------------------|-------------|
| `backend`  | `cfd-api`      | `ghcr.io/equa/cfd-backend:beta`               | `5001:5001` |
| `viz`      | `cfd-viz`      | `ghcr.io/equa/equa-cfd-viewer:beta`           | —           |
| `frontend` | `cfd-frontend` | `ghcr.io/equa/cfd-frontend:beta`              | `8080:80`   |

They share the network `cfd-net`, so they reach each other by container name,
and the volume `cfd-home` (the cases; read-only in `cfd-viz`). The frontend is
then at `http://localhost:8080`, and a backend entry such as
`"wsl": {"server_url": "http://localhost:5001"}` points the other commands at it.

`stack` needs no backend: `--host` and `--server-url` are ignored. Its output
follows the same contract as every other command. `up` and `status` return
each container's state; `ok` is `true` only when all of them are running (a
stopped or missing container is `ok: false` with exit 0, like `save`'s
negative outcomes). Podman's own output goes to stderr.

```jsonc
{"ok": true, "exit": 0, "result": {"status": "running", "network": "cfd-net", "volume": "cfd-home",
  "containers": [{"service": "backend", "name": "cfd-api", "state": "running",
                  "id": "3a9de6e18ef8", "image": "ghcr.io/equa/cfd-backend:beta", "ports": ["5001:5001"]}, ...]}}
```

`status` is `running` (all), `partial` or `stopped` (none); a container that
doesn't exist has state `missing`. On Windows and macOS the podman machine must
be running (`podman machine start`); `up`, `down` and `status` check that first.

The built-in defaults need no config. The `containers` section overrides them,
and can switch services off or add new ones; list only what differs:

```json
"containers": {
    "net": "cfd-net",
    "volume": "cfd-home",
    "backend": {
        "image": "ghcr.io/equa/cfd-backend:beta",
        "env": { "CFD_N_CORES": 8, "FOAM_OPMPI_FLAGS": "" }
    },
    "frontend": { "ports": ["9090:80"] }
}
```

- Top level: `engine` (default `podman`; a full path if it isn't on `PATH`),
  `net`, `volume`. Run `stack down` before changing `net`: it also identifies
  the stack's containers (below).
- Per service (`backend`, `frontend`, `viz`, or a new one):
  - `enabled` — `false` leaves the service out of `up` and `status`.
  - `name` — the container name, which is also how the others reach it
    (defaults `cfd-api`, `cfd-viz`, `cfd-frontend`; `cfd-<key>` for a new
    service). Rename one, and point the others' `env` URLs at the new name.
  - `image`, `user` (`""` runs as the image's own user).
  - `restart` — default `unless-stopped`; `""` leaves the engine's default.
  - `env` — merged per variable over the defaults; `null` removes one.
  - `ports`, `volumes`, `command` — each replaces the default list. In a
    mount, `{volume}` stands for the stack's volume.
  - `args` — extra `podman run` options, passed through as given, before the
    image: `["--shm-size", "2g", "--cpus", "8"]`.
- Any other key under `containers` adds a service, started after the built-in
  ones. It must give an `image`; everything else starts empty, except
  `restart`. So a misspelled service name (`backnd`) is still an error, unless
  it also has an image.
- An unknown key inside a service is an error, so a typo can't silently fall
  back to a default; so are two services with the same container name.

For a distributed setup, for example, add the standalone file server and point
the backend at it:

```json
"containers": {
    "backend": { "env": { "FILESERVER_URL": "http://cfd-fileserver:5002" } },
    "frontend": { "env": { "FILESERVER_URL": "http://cfd-fileserver:5002" } },
    "fileserver": {
        "image": "ghcr.io/equa/cfd-file-server:beta",
        "user": "cfd",
        "env": { "ENABLE_BACKEND": "0", "ENABLE_FILESERVER": "1", "CFD_PORT": "5002",
                 "CFD_SRV_HOME": "/opt/cfd", "CFD_UPLOAD_FOLDER": "/home/cfd/uploads" },
        "ports": ["5002:5002"],
        "command": ["/opt/cfd/bin/start-cfd-service.sh"]
    }
}
```

`up` labels every container it starts with `cfd-client.stack=<net>`. `up` and
`down` remove the containers the config names, disabled ones included, and
any other container with that label. So renaming, disabling or deleting a
service never leaves an old container holding its ports or the network.

The backend's defaults: no `CFD_N_CORES` (it isn't required, and setting it
caps the cores a run may use), `FOAM_OPMPI_FLAGS` empty, and no
`FILESERVER_URL` — with it set, `cfd-api` would fetch and publish cases over
HTTP there instead of using its own upload folder. Uploads live inside the
`cfd-api` container (`/tmp/uploads`), so `up`, which recreates the containers,
clears them; the cases in `cfd-home` are kept.

### Hardening the podman machine (Windows)

On Windows, podman runs the containers in a WSL2 distro, the podman machine
(`podman-machine-default` unless you create another). By default that distro
mounts the Windows drives (`/mnt/c`, ...) and can start Windows programs. The
stack needs neither: cases go through `upload` and the `cfd-home` volume, never
through a Windows folder. `stack machine harden` turns both off, which some IT
admins ask for. Run it once during setup, after installing podman (or Podman
Desktop) and creating the machine:

```sh
cfd-client stack machine harden   # then: cfd-client stack up
```

It merges these settings into the distro's `/etc/wsl.conf`, keeping what podman
wrote there itself (`[user] default=user`, which podman needs):

```ini
# no Windows drives under /mnt
[automount]
enabled=false

# no starting Windows programs, no Windows folders on PATH
[interop]
enabled=false
appendWindowsPath=false
```

If the file changed, it restarts the machine (`podman machine stop`,
`wsl --terminate`, `podman machine start`) so the settings apply; the
containers are stopped by that, so run `stack up` afterwards. Running it again
changes nothing. A machine that was stopped is edited and left stopped.

`stack machine status` checks the running machine itself, not just the file:
no Windows drive mounted, interop off, and the settings in `wsl.conf`.
`ok` is `true` only when all of that holds (`hardened: true`). A stopped machine
isn't touched and reports `running: false`, `ok: false`.

```jsonc
{"ok": true, "exit": 0, "result": {"machine": "podman-machine-default",
  "distro": "podman-machine-default", "running": true, "hardened": true,
  "conf_missing": [], "windows_mounts": [], "interop": false}}
```

`stack status` (and so `stack up`) includes the same check as a `machine`
field on Windows, without affecting `ok`. Recreating the machine (a reset in
Podman Desktop, `podman machine rm` + `init`) loses the settings, and this is
where that shows: run `harden` again.

Config, under `containers` (both keys optional):

```json
"machine": {
    "name": "podman-machine-default",
    "wsl_conf": { "automount": { "mountFsTab": false }, "interop": { "appendWindowsPath": null } }
}
```

- `name` — the podman machine; default: podman's default machine.
- `wsl_conf` — section → key → value, merged per key over the three defaults;
  `null` drops a key (or a whole section) from what `harden` enforces.

This is not a hard boundary: root inside the distro can edit `wsl.conf` back.
It prevents casual and accidental access and shows the intent; IT admins can
also enforce WSL settings centrally (Group Policy or Intune).

## Notes on the backend contract

- **Upload** sends the file as the **raw request body** (not multipart), always
  with a `Content-Length` (a sized, non-chunked body), which the server requires.
- If the upload path is a **directory**, it is zipped first (contents at the
  archive root, matching the IDA ICE case-zip layout) to a temporary file and
  uploaded as `<dir>.zip` (override with `--name`); the temp zip is then removed.
- The server sanitises the URL name and stores files **flat** in its upload
  folder, so use plain names like `<uuid>.zip` — path separators are flattened
  server-side.
- **Download** streams to a `*.part` temp then renames, so a partial transfer
  never leaves a truncated file in place. Percent (with `--progress`) is derived
  from the response `Content-Length`; a length-less (chunked) reply just yields
  no mid-transfer progress lines.

## Using it from Lisp (pattern)

Run the executable, capture stdout, check the exit code, and parse the JSON:

```
run:  cfd-client --config <cfg> upload <zip> --name <id>.zip
ok:   exit 0  → parse result.uploaded / result.bytes
fail: exit 1  → read error string from the JSON
```

Uploading the case zip is only the first step; triggering setup/solve and
reading run status use the backend's other `/api/*` endpoints (see the backend
`api.yml`), which can be added to this tool as needed.

## Source layout

- `main.go` — CLI parsing, dispatch, the JSON/exit-code output contract.
- `client.go` — the HTTP client and its operations.
- `config.go` — config file discovery and backend resolution.
- `stack.go` — the `stack` commands: container defaults, the `containers`
  config section, and the podman calls.
- `machine.go` — `stack machine harden|status`: the podman machine's
  `wsl.conf` on Windows.
