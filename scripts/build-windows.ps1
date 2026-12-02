[CmdletBinding()]
param(
    [string]$Go = 'go',
    [switch]$RefreshIcon
)

$ErrorActionPreference = 'Stop'
$oldCgo = $env:CGO_ENABLED
$oldOs = $env:GOOS
$oldArch = $env:GOARCH
Push-Location (Split-Path -Parent $PSScriptRoot)
try {
    if ($RefreshIcon) {
        & $Go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico internal/tray/icon.ico -o cmd/cc-gateway/icon_windows_amd64.syso
        if ($LASTEXITCODE -ne 0) { throw 'Icon resource generation failed.' }
    }
    $version = $env:CC_GATEWAY_VERSION
    if (-not $version) {
        try { $version = (git describe --tags --abbrev=0 2>$null) } catch { $version = $null }
    }
    if ($version) { $version = $version -replace '^v', '' }
    $ldflags = '-H=windowsgui -s -w'
    if ($version) { $ldflags += " -X cc-gateway/internal/mcp.Version=$version" }
    $env:CGO_ENABLED = '0'
    $env:GOOS = 'windows'
    $env:GOARCH = 'amd64'
    New-Item -ItemType Directory -Path dist -Force | Out-Null
    & $Go build -trimpath "-ldflags=$ldflags" -o dist/cc-gateway.exe ./cmd/cc-gateway
    if ($LASTEXITCODE -ne 0) { throw 'Windows build failed.' }
    $asset = Get-Item -LiteralPath dist/cc-gateway.exe
    '{0} ({1:N0} bytes)' -f $asset.FullName, $asset.Length
}
finally {
    $env:CGO_ENABLED = $oldCgo
    $env:GOOS = $oldOs
    $env:GOARCH = $oldArch
    Pop-Location
}
