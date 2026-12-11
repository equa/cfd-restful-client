<#
.SYNOPSIS
    Build the cfd-client Windows executable, smoke-test it, and install it.

.DESCRIPTION
    Windows counterpart of `make build`: compiles a static, dependency-free
    cfd-client.exe (CGO disabled, symbols stripped) next to this script, then
    runs smoke tests so a build isn't declared good until the binary actually
    runs:
      1. --help          prints usage and exits 0
      2. config          resolves a backend and emits the JSON envelope (ok:true)
      3. bogus command   fails cleanly (ok:false, exit 1) -- the error contract
      4. config          the shipped config resolves its default backend
      5. stack config    the shipped config's "containers" section is valid

    Tests 4 and 5 read the shipped config explicitly (--config), so a per-user
    config in %LOCALAPPDATA%\ice-cfd\ can't stand in for it. Neither needs a
    server or podman.

    Only when every test passes are the exe and the config copied to
    -InstallDir; a failed build leaves the installed ones untouched.

.PARAMETER Output
    Output binary name (default: cfd-client.exe, built next to this script).

.PARAMETER Config
    The config shipped with the exe (default: cfd_client_config.json, next to
    this script).

.PARAMETER InstallDir
    Where the exe and the config are installed (default: ..\..\..\bin\CFD from
    this script, the IDA ICE tree).

.PARAMETER NoInstall
    Build and test only; install nothing.

.PARAMETER ServerUrl
    Server URL used for the (server-less) config smoke test.

.EXAMPLE
    ./build.ps1
    ./build.ps1 -NoInstall
    ./build.ps1 -InstallDir C:\ida\bin\CFD
#>
param(
    [string]$Output = "cfd-client.exe",
    [string]$Config = "cfd_client_config.json",
    [string]$InstallDir = (Join-Path $PSScriptRoot "..\..\..\bin\CFD"),
    [switch]$NoInstall,
    [string]$ServerUrl = "http://localhost:5001"
)

Set-StrictMode -Version Latest
$ErrorActionPreference = "Stop"
Set-Location -Path $PSScriptRoot

# --- prerequisites --------------------------------------------------------- #
if (-not (Get-Command go -ErrorAction SilentlyContinue)) {
    Write-Error "Go toolchain not found on PATH. Install Go from https://go.dev/dl/ and retry."
    exit 1
}
Write-Host ("Go: " + (go version)) -ForegroundColor DarkGray

$exe = Join-Path $PSScriptRoot $Output
$cfg = Join-Path $PSScriptRoot $Config
if (-not (Test-Path $cfg)) {
    Write-Error "Config to ship not found: $cfg"
    exit 1
}

# --- build ----------------------------------------------------------------- #
Write-Host "Building $Output ..." -ForegroundColor Cyan
$env:CGO_ENABLED = "0"     # static binary; no C toolchain needed
go build -ldflags "-s -w" -o $exe .
if ($LASTEXITCODE -ne 0) { Write-Error "go build failed."; exit 1 }
Write-Host ("Built {0} ({1:N0} bytes)" -f $Output, (Get-Item $exe).Length) -ForegroundColor Green

# --- smoke tests ----------------------------------------------------------- #
$failures = 0
function Test-Step {
    param([string]$Name, [scriptblock]$Body)
    try {
        & $Body
        Write-Host "  PASS  $Name" -ForegroundColor Green
    } catch {
        $script:failures++
        Write-Host "  FAIL  $Name -- $($_.Exception.Message)" -ForegroundColor Red
    }
}

Write-Host "Smoke tests:" -ForegroundColor Cyan

# 1. --help prints usage and exits 0
Test-Step "--help prints usage (exit 0)" {
    $out = & $exe --help 2>&1
    if ($LASTEXITCODE -ne 0) { throw "exit $LASTEXITCODE" }
    if (($out -join "`n") -notmatch "usage:") { throw "no 'usage:' in output" }
}

# 2. config resolves and emits the JSON envelope (ok:true), server-less
Test-Step "config emits ok:true (--server-url)" {
    $out = & $exe --server-url $ServerUrl config
    if ($LASTEXITCODE -ne 0) { throw "exit $LASTEXITCODE" }
    $j = $out | ConvertFrom-Json
    if (-not $j.ok) { throw "ok was not true: $out" }
    if ($j.result.server_url -ne $ServerUrl) { throw "server_url mismatch: $($j.result.server_url)" }
}

# 3. a bogus command fails cleanly: ok:false, exit 1 (the error contract)
Test-Step "bad command fails cleanly (ok:false, exit 1)" {
    $out = & $exe __nope__ 2>&1
    if ($LASTEXITCODE -ne 1) { throw "expected exit 1, got $LASTEXITCODE" }
    $j = $out | ConvertFrom-Json
    if ($j.ok) { throw "ok should be false" }
}

# 4. the shipped config resolves its default backend
Test-Step "shipped config: default backend resolves ($Config)" {
    $out = & $exe --config $cfg config
    if ($LASTEXITCODE -ne 0) { throw "exit $LASTEXITCODE`: $out" }
    $j = $out | ConvertFrom-Json
    if (-not $j.ok) { throw "ok was not true: $out" }
}

# 5. the shipped config's "containers" section is valid (a typo is an error)
Test-Step "shipped config: stack config is valid ($Config)" {
    $out = & $exe --config $cfg stack config
    if ($LASTEXITCODE -ne 0) { throw "exit $LASTEXITCODE`: $out" }
    $j = $out | ConvertFrom-Json
    if (-not $j.ok) { throw "ok was not true: $out" }
}

if ($failures -gt 0) {
    Write-Host "$failures test(s) failed; nothing installed." -ForegroundColor Red
    exit 1
}

# --- install --------------------------------------------------------------- #
if ($NoInstall) {
    Write-Host "All good: $Output built and smoke-tested (not installed: -NoInstall)." -ForegroundColor Green
    exit 0
}
New-Item -ItemType Directory -Force -Path $InstallDir | Out-Null
$dest = (Resolve-Path $InstallDir).Path
Copy-Item -Path $exe -Destination (Join-Path $dest $Output) -Force
Copy-Item -Path $cfg -Destination (Join-Path $dest $Config) -Force
Write-Host "Installed $Output and $Config to $dest" -ForegroundColor Blue
Write-Host "All good: $Output built, smoke-tested and installed." -ForegroundColor Green
exit 0
