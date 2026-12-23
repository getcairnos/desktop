<#
.SYNOPSIS
    Validate CairnOS Desktop latest.json against the router release-feed contract.
.DESCRIPTION
    Zero-dependency schema contract validator for latest.json:
      - version: vX.Y.Z
      - sha256 / zip_sha256 / setup_sha256: 64-char lowercase hex
      - size_bytes / zip_size_bytes / setup_size_bytes: positive integers
      - download_url / zip_download_url / setup_download_url (/ setup_latest_download_url):
        strictly https://github.com/getcairnos/desktop/releases/... with no userinfo,
        no query/fragment, no path traversal, and matching single-segment filename.
.EXAMPLE
    .\scripts\validate_latest_json.ps1 -Path latest.json
#>
param(
    [string]$Path = "latest.json",
    [string]$RepoSlug = "getcairnos/desktop"
)

$ErrorActionPreference = "Stop"

if (-not (Test-Path -LiteralPath $Path)) {
    Write-Error "[validate-latest] File not found: $Path"
    exit 1
}

$raw = Get-Content -LiteralPath $Path -Raw -Encoding UTF8
try {
    $doc = $raw | ConvertFrom-Json
} catch {
    Write-Error "[validate-latest] Invalid JSON in ${Path}: $_"
    exit 1
}

$errors = New-Object System.Collections.Generic.List[string]

function Add-Err([string]$msg) {
    $errors.Add($msg)
}

function Test-SafeFilename([string]$name, [string]$ext) {
    if ([string]::IsNullOrWhiteSpace($name) -or $name.Trim() -ne $name) { return $false }
    if ($name.Contains("/") -or $name.Contains("\") -or $name.Contains("..")) { return $false }
    if ($name -notmatch '^[A-Za-z0-9._-]+$') { return $false }
    if ($ext -and -not $name.EndsWith($ext, [System.StringComparison]::OrdinalIgnoreCase)) { return $false }
    return $true
}

function Test-Sha256([string]$field, $val) {
    $s = if ($null -eq $val) { "" } else { [string]$val }
    if ($s -cnotmatch '^[0-9a-f]{64}$') {
        Add-Err "${field}: must be 64 lowercase hex chars (got '$s')"
    }
}

function Test-PositiveInt([string]$field, $val) {
    $isIntType = ($val -is [int]) -or ($val -is [int64]) -or ($val -is [uint32]) -or ($val -is [uint64])
    if (-not $isIntType -or [int64]$val -le 0) {
        Add-Err "${field}: must be a positive integer (got '$val')"
    }
}

function Test-OfficialUrl([string]$field, $val, [string]$expectedPrefix, [string]$expectedFilename, [string]$expectedExt) {
    $s = if ($null -eq $val) { "" } else { [string]$val }
    if ([string]::IsNullOrEmpty($s) -or $s.Trim() -ne $s) {
        Add-Err "${field}: empty or padded URL"
        return
    }
    if ($s.Contains("?") -or $s.Contains("#") -or $s.Contains("\") -or $s.Contains("..")) {
        Add-Err "${field}: query, fragment, backslash, or path traversal disallowed ('$s')"
        return
    }
    $uri = $null
    if (-not [System.Uri]::TryCreate($s, [System.UriKind]::Absolute, [ref]$uri)) {
        Add-Err "${field}: malformed URL ('$s')"
        return
    }
    if ($uri.Scheme -cne "https" -or $uri.Host -cne "github.com" -or -not $uri.IsDefaultPort) {
        Add-Err "${field}: must use https://github.com ('$s')"
        return
    }
    if (-not [string]::IsNullOrEmpty($uri.UserInfo) -or -not [string]::IsNullOrEmpty($uri.Query) -or -not [string]::IsNullOrEmpty($uri.Fragment)) {
        Add-Err "${field}: userinfo, query, and fragment are disallowed ('$s')"
        return
    }
    $p = $uri.AbsolutePath
    if ($p.Contains("//")) {
        Add-Err "${field}: unnormalized path ('$s')"
        return
    }
    if (-not $p.StartsWith($expectedPrefix, [System.StringComparison]::Ordinal)) {
        Add-Err "${field}: path must start with '$expectedPrefix' (got '$p')"
        return
    }
    $leaf = $p.Substring($expectedPrefix.Length)
    if (-not (Test-SafeFilename $leaf $expectedExt)) {
        Add-Err "${field}: invalid release asset filename '$leaf'"
        return
    }
    if ($expectedFilename -and $leaf -cne $expectedFilename) {
        Add-Err "${field}: URL filename '$leaf' does not match '$expectedFilename'"
    }
}

$version = if ($null -eq $doc.version) { "" } else { [string]$doc.version }
if ($version -cnotmatch '^v\d+\.\d+\.\d+$') {
    Add-Err "version: must match vX.Y.Z (got '$version')"
}

$minCoreVersion = if ($null -eq $doc.min_core_version) { "" } else { [string]$doc.min_core_version }
if ($minCoreVersion -cnotmatch '^\d+\.\d+\.\d+$') {
    Add-Err "min_core_version: must match X.Y.Z (got '$minCoreVersion')"
}

Test-Sha256 "sha256" $doc.sha256
Test-Sha256 "zip_sha256" $doc.zip_sha256
Test-Sha256 "setup_sha256" $doc.setup_sha256

Test-PositiveInt "size_bytes" $doc.size_bytes
Test-PositiveInt "zip_size_bytes" $doc.zip_size_bytes
Test-PositiveInt "setup_size_bytes" $doc.setup_size_bytes

$zipFilename = if ($null -eq $doc.zip_filename) { "" } else { [string]$doc.zip_filename }
$setupFilename = if ($null -eq $doc.setup_filename) { "" } else { [string]$doc.setup_filename }
if (-not (Test-SafeFilename $zipFilename ".zip")) {
    Add-Err "zip_filename: invalid .zip filename ('$zipFilename')"
}
if (-not (Test-SafeFilename $setupFilename ".exe")) {
    Add-Err "setup_filename: invalid .exe filename ('$setupFilename')"
}

if ($version -cmatch '^v\d+\.\d+\.\d+$') {
    $dlPrefix = "/$RepoSlug/releases/download/$version/"
    Test-OfficialUrl "download_url" $doc.download_url $dlPrefix $zipFilename ".zip"
    Test-OfficialUrl "zip_download_url" $doc.zip_download_url $dlPrefix $zipFilename ".zip"
    Test-OfficialUrl "setup_download_url" $doc.setup_download_url $dlPrefix $setupFilename ".exe"
}

if ($null -ne $doc.PSObject.Properties["setup_latest_download_url"] -and -not [string]::IsNullOrWhiteSpace([string]$doc.setup_latest_download_url)) {
    $latestPrefix = "/$RepoSlug/releases/latest/download/"
    $setupLatestFilename = if ($null -ne $doc.PSObject.Properties["setup_latest_filename"]) { [string]$doc.setup_latest_filename } else { "" }
    Test-OfficialUrl "setup_latest_download_url" $doc.setup_latest_download_url $latestPrefix $setupLatestFilename ".exe"
}

if ($errors.Count -gt 0) {
    Write-Host "[validate-latest] FAIL ($($errors.Count) issue(s)):" -ForegroundColor Red
    foreach ($e in $errors) {
        Write-Host "  - $e" -ForegroundColor Red
    }
    exit 1
}

Write-Host "[validate-latest] PASS: $Path (version=$version, setup=$setupFilename, zip=$zipFilename)" -ForegroundColor Green
exit 0
