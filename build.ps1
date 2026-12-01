<#
.SYNOPSIS
    Cross-compile localsend-daemon for Android and pack a Magisk / KernelSU module zip.

.EXAMPLE
    pwsh -File build.ps1            # build arm64 + arm + amd64, pack the zip
    pwsh -File build.ps1 -Test      # also run the protocol smoke test on the host
#>
[CmdletBinding()]
param(
    [switch]$Test,
    [switch]$SkipZip
)

$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot

$props = @{}
Get-Content -LiteralPath (Join-Path $PSScriptRoot 'module/module.prop') | ForEach-Object {
    if ($_ -match '^\s*([A-Za-z0-9_]+)\s*=\s*(.*)$') { $props[$Matches[1]] = $Matches[2].Trim() }
}
$version = $props['version']
$id = $props['id']

Write-Host "== localsend-daemon $version ==" -ForegroundColor Cyan

# --- sanity ------------------------------------------------------------------
$fmt = & gofmt -l .
if ($fmt) { throw "gofmt would reformat: $($fmt -join ', ')" }
& go vet ./...
if ($LASTEXITCODE -ne 0) { throw 'go vet failed' }

if ($Test) {
    Write-Host '-- smoke test (host build)' -ForegroundColor Yellow
    $hostExe = Join-Path $env:TEMP 'localsend-daemon-host.exe'
    & go build -trimpath -o $hostExe .
    if ($LASTEXITCODE -ne 0) { throw 'host build failed' }
    & python (Join-Path $PSScriptRoot 'test_smoke.py') $hostExe
    if ($LASTEXITCODE -ne 0) { throw 'smoke test failed' }
}

# --- build the Android binaries ---------------------------------------------
$out = Join-Path $PSScriptRoot 'out'
$modDir = Join-Path $out $id
$binDir = Join-Path $modDir 'bin'
Remove-Item -LiteralPath $modDir -Recurse -Force -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force -Path $binDir | Out-Null

$targets = @(
    @{ GOARCH = 'arm64'; GOARM = '';  Name = 'localsend-daemon-arm64' },
    @{ GOARCH = 'arm';   GOARM = '7'; Name = 'localsend-daemon-arm'   },
    @{ GOARCH = 'amd64'; GOARM = '';  Name = 'localsend-daemon-amd64' }
)

$env:CGO_ENABLED = '0'
foreach ($t in $targets) {
    $env:GOOS = 'linux'
    $env:GOARCH = $t.GOARCH
    if ($t.GOARM) { $env:GOARM = $t.GOARM } else { Remove-Item Env:\GOARM -ErrorAction SilentlyContinue }
    $dest = Join-Path $binDir $t.Name
    Write-Host ("-- building {0}/{1} -> {2}" -f $env:GOOS, $env:GOARCH, $t.Name) -ForegroundColor DarkGray
    & go build -trimpath -ldflags '-s -w' -o $dest .
    if ($LASTEXITCODE -ne 0) { throw "build failed for $($t.GOARCH)" }
}
Remove-Item Env:\GOOS, Env:\GOARCH -ErrorAction SilentlyContinue

# --- assemble the module -----------------------------------------------------
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'module/module.prop') -Destination $modDir
Get-ChildItem -LiteralPath (Join-Path $PSScriptRoot 'module') -Filter *.sh | ForEach-Object {
    Copy-Item -LiteralPath $_.FullName -Destination $modDir
}
# WebUI is optional for Magisk but required for the KernelSU control panel.
$webroot = Join-Path $PSScriptRoot 'module/webroot'
if (Test-Path -LiteralPath $webroot) {
    Copy-Item -LiteralPath $webroot -Destination $modDir -Recurse -Force
}
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'README.md') -Destination (Join-Path $modDir 'README.md') -ErrorAction SilentlyContinue
Copy-Item -LiteralPath (Join-Path $PSScriptRoot 'README.zh-CN.md') -Destination (Join-Path $modDir 'README.zh-CN.md') -ErrorAction SilentlyContinue

# Shell scripts must keep LF line endings.
Get-ChildItem -LiteralPath $modDir -Filter *.sh | ForEach-Object {
    $text = [System.IO.File]::ReadAllText($_.FullName) -replace "`r`n", "`n"
    [System.IO.File]::WriteAllText($_.FullName, $text, (New-Object System.Text.UTF8Encoding($false)))
}

Get-ChildItem -LiteralPath $binDir | ForEach-Object {
    Write-Host ("   {0,-24} {1,8:N1} MB" -f $_.Name, ($_.Length / 1MB)) -ForegroundColor DarkGray
}

if (-not $SkipZip) {
    $dist = Join-Path $PSScriptRoot 'dist'
    New-Item -ItemType Directory -Force -Path $dist | Out-Null
    $zip = Join-Path $dist "localsend-daemon-$version.zip"
    Remove-Item -LiteralPath $zip -Force -ErrorAction SilentlyContinue
    Push-Location -LiteralPath $modDir
    try {
        Compress-Archive -Path * -DestinationPath $zip -CompressionLevel Optimal
    }
    finally {
        Pop-Location
    }
    Write-Host ("== module -> {0} ({1:N2} MB) ==" -f $zip, ((Get-Item -LiteralPath $zip).Length / 1MB)) -ForegroundColor Green
}
