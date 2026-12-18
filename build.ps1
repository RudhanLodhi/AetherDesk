$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $MyInvocation.MyCommand.Path

$env:GOROOT = Join-Path $root "tools\go"
$env:GOPATH = Join-Path $root "tools\gopath"
$env:GOMODCACHE = Join-Path $root "tools\gopath\pkg\mod"
$env:GOCACHE = Join-Path $root "tools\cache"
$env:GOTMPDIR = Join-Path $root "tools\tmp"
$env:CGO_ENABLED = "0"
$env:GOOS = "windows"
$env:GOARCH = "amd64"
$env:PATH = (Join-Path $root "tools\go\bin") + ";" + (Join-Path $root "tools\gopath\bin") + ";" + $env:PATH

Push-Location $root
try {
    Write-Host "Building standalone AetherDesk.exe..." -ForegroundColor Cyan
    go build -trimpath -ldflags="-s -w -H=windowsgui" -o (Join-Path $root "AetherDesk.exe") ./cmd/pc-share
    $info = Get-Item (Join-Path $root "AetherDesk.exe")
    Write-Host ("Built: {0} ({1:N2} MB)" -f $info.FullName, ($info.Length / 1MB)) -ForegroundColor Green
} finally {
    Pop-Location
}
