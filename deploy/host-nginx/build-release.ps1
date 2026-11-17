# build-release.ps1 - PowerShell port of deploy/production/build-release.sh
#
# Why this exists: Git Bash cannot start under the Windows sandbox (Cygwin needs
# named pipes), while build-release.sh is the single source of truth for release
# artifacts. This script mirrors its steps and its self-checks (contact email,
# SEO/GEO files, 404.html, sitemap base url, binary presence).
#
# Usage (from any directory; the script locates the repo root itself):
#   powershell -NoProfile -ExecutionPolicy Bypass -File deploy\host-nginx\build-release.ps1
# Overridable env vars: RELEASE_DIR (default <repo>/dist-release), PUBLIC_BASE_URL
#
# ASCII ONLY. Windows PowerShell 5.1 decodes BOM-less UTF-8 as ANSI, so any CJK
# character in this file corrupts parsing (it silently breaks variable binding).
# Keep every line here ASCII; no exceptions.
$ErrorActionPreference = 'Stop'

# $PSScriptRoot = <repo>/deploy/host-nginx, so two levels up is the repo root.
$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
if (-not $root) { throw "cannot resolve repo root from $PSScriptRoot" }
$out  = if ($env:RELEASE_DIR) { $env:RELEASE_DIR } else { Join-Path $root 'dist-release' }
$site = if ($env:PUBLIC_BASE_URL) { $env:PUBLIC_BASE_URL } else { 'https://blogroam.sumora.cn' }
$contact = 'hello@blogroam.com'

if ($site -match 'REPLACE_ME|example\.(com|net|org)') { throw "PUBLIC_BASE_URL is a placeholder: $site" }

if (Test-Path $out) { throw "release dir already exists: $out (move it away or set RELEASE_DIR)" }
New-Item -ItemType Directory -Force -Path $out | Out-Null
New-Item -ItemType Directory -Force -Path (Join-Path $out 'web') | Out-Null

Write-Host "[repo] $root"
Write-Host "[out ] $out"

Write-Host '[1/5] cross-compile blogfeed (CGO_ENABLED=0, linux/amd64)'
# Default GOCACHE lives under AppData, outside the sandboxed workspace -> access denied.
# Point build cache and tmp at the process temp dir (writable) so no escalation is needed.
$env:GOCACHE  = Join-Path $env:TEMP 'blogroam-gocache'
$env:GOTMPDIR = Join-Path $env:TEMP 'blogroam-gotmp'
New-Item -ItemType Directory -Force -Path $env:GOCACHE, $env:GOTMPDIR | Out-Null
Write-Host "  GOCACHE=$env:GOCACHE"
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
Push-Location $root
try {
    & go build -ldflags='-s -w' -o (Join-Path $out 'blogfeed') ./cmd/blogfeed
    if ($LASTEXITCODE -ne 0) { throw "go build failed exit=$LASTEXITCODE" }
} finally { Pop-Location }

Write-Host '[2/5] build Astro static site'
$webOut = (Join-Path $out 'web') -replace '\\', '/'
$buildWarn = 0
Push-Location (Join-Path $root 'web')
try {
    $env:PUBLIC_BASE_URL = $site
    & npm.cmd run build -- --outDir $webOut
    if ($LASTEXITCODE -ne 0) {
        Write-Warning "astro build exit=$LASTEXITCODE, decide by artifact checks"
        $buildWarn = 1
    }
} catch {
    Write-Warning "astro build threw: $($_.Exception.Message)"
    $buildWarn = 1
} finally { Pop-Location }

Write-Host '[3/5] collect migrations and ops files'
Copy-Item -Recurse (Join-Path $root 'migrations') (Join-Path $out 'migrations')
$destDeploy = Join-Path $out 'deploy'
New-Item -ItemType Directory -Force -Path $destDeploy | Out-Null
foreach ($f in 'release.sh','rollback.sh','backup.sh','restore-check.sh') {
    Copy-Item (Join-Path $root "deploy\$f") $destDeploy
}
Copy-Item -Recurse (Join-Path $root 'deploy\production') (Join-Path $destDeploy 'production')

Write-Host '[4/5] artifact checks'
$webDir = Join-Path $out 'web'

function Find-Text([string]$dir, [string]$needle) {
    Get-ChildItem $dir -Recurse -File |
        Select-String -SimpleMatch $needle -List |
        Select-Object -First 1
}

if (Find-Text $webDir 'hello@example.com') { throw 'placeholder email hello@example.com still in web/' }
if (-not (Find-Text $webDir $contact))    { throw "contact email $contact not found in web/" }

foreach ($seo in 'robots.txt','sitemap.xml','llms.txt','llms-full.txt') {
    $p = Join-Path $webDir $seo
    if (-not (Test-Path $p) -or (Get-Item $p).Length -eq 0) { throw "missing web/$seo" }
}
$p404 = Join-Path $webDir '404.html'
if (-not (Test-Path $p404) -or (Get-Item $p404).Length -eq 0) { throw 'missing web/404.html' }

$sitemap = Get-Content (Join-Path $webDir 'sitemap.xml') -Raw
if ($sitemap -notlike "*$site*") { throw "sitemap.xml does not use PUBLIC_BASE_URL=$site" }

$bin = Join-Path $out 'blogfeed'
if (-not (Test-Path $bin) -or (Get-Item $bin).Length -eq 0) { throw 'missing blogfeed binary' }
if (-not (Test-Path (Join-Path $webDir 'index.html'))) { throw 'missing web/index.html' }

Write-Host '[5/5] write RELEASE_INFO.txt'
$head  = (& git -C $root rev-parse --short HEAD 2>$null)
$dirty = (@(& git -C $root status --porcelain 2>$null) | Measure-Object).Count
$upCount = (Get-ChildItem (Join-Path $root 'migrations') -Filter *.up.sql).Count
$goVer = (& go version)
$now = [DateTime]::UtcNow.ToString('yyyy-MM-ddTHH:mm:ssZ')

@(
    "build time (UTC): $now"
    "git HEAD:         $head"
    "dirty changes:    $dirty"
    "Go:               $goVer"
    "migrations:       $upCount up files"
    "contact email:    $contact"
    "site base url:    $site"
    "build warning:    $buildWarn (0=ok, 1=astro nonzero but artifacts ok)"
    "target:           linux/amd64, CGO_ENABLED=0"
) | Set-Content (Join-Path $out 'RELEASE_INFO.txt') -Encoding UTF8

Write-Host ''
Write-Host "release ready: $out"
Get-Content (Join-Path $out 'RELEASE_INFO.txt')
$size = (Get-ChildItem $out -Recurse -File | Measure-Object -Property Length -Sum).Sum
Write-Host ("total size: {0:N1} MB" -f ($size / 1MB))
if ($dirty -ne 0) {
    Write-Warning "working tree has $dirty uncommitted/untracked changes - make sure the release matches a commit"
}
