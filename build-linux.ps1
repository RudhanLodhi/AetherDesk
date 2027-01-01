$ErrorActionPreference = "Stop"

$env:GOROOT     = "d:\PC-Share\tools\go"
$env:GOPATH     = "d:\PC-Share\tools\gopath"
$env:GOMODCACHE = "d:\PC-Share\tools\gopath\pkg\mod"
$env:GOCACHE    = "d:\PC-Share\tools\cache"
$env:GOTMPDIR   = "d:\PC-Share\tools\tmp"
$env:PATH       = "$env:GOROOT\bin;$env:PATH"
$env:CGO_ENABLED = "0"

Write-Host "Building standalone AetherDesk-linux-amd64..."
$env:GOOS   = "linux"
$env:GOARCH = "amd64"
go build -trimpath -ldflags="-s -w" -o "d:\PC-Share\AetherDesk-linux-amd64" ./cmd/pc-share
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$fi = Get-Item "d:\PC-Share\AetherDesk-linux-amd64"
Write-Host ("Built: {0} ({1:N2} MB)" -f $fi.FullName, ($fi.Length / 1MB))

Write-Host "Building standalone AetherDesk-linux-arm64..."
$env:GOOS   = "linux"
$env:GOARCH = "arm64"
go build -trimpath -ldflags="-s -w" -o "d:\PC-Share\AetherDesk-linux-arm64" ./cmd/pc-share
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

$fiArm = Get-Item "d:\PC-Share\AetherDesk-linux-arm64"
Write-Host ("Built: {0} ({1:N2} MB)" -f $fiArm.FullName, ($fiArm.Length / 1MB))
