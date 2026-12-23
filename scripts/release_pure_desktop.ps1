<#
.SYNOPSIS
    CairnHelper (成蹊电脑助手) 纯白自动化构建、合规扫描、绿色打包与自更新清单生成脚本 (P2-1)。
.DESCRIPTION
    1. 纯白合规扫描门禁：递归扫描源码与用户文档，拦截拼音误用、内部仓库词、第三方内核敏感词、私有本机路径及废弃 GeoIP 署名；
    2. 质量门禁：执行 go vet ./... 与 go test -count=1 ./...；
    3. 确定性编译打包：Windows amd64 原生编译（含 PE 资源与 asInvoker 清单，零 UPX），生成
       CairnHelper-v<Ver>-windows-amd64.zip、SHA256SUMS.txt 与标准 latest.json；
    4. 支持 -DryRun（仅本地扫描、构建、打包与清单校验，不推送 GitHub Release）。
.EXAMPLE
    .\scripts\release_pure_desktop.ps1 -DryRun
    .\scripts\release_pure_desktop.ps1 -DryRun -BuildTag 1219-1030
#>
param(
    [switch]$DryRun,
    [switch]$ComplianceOnly,
    [switch]$RegenerateRsrc,
    [string]$BuildTag = "",
    [string]$GitHubRepo = "getcairnos/desktop"
)

$ErrorActionPreference = "Stop"

$ScriptDir  = Split-Path -Parent $MyInvocation.MyCommand.Path
$RepoRoot   = Split-Path -Parent $ScriptDir
$AppDir     = Join-Path $RepoRoot "app"
$DistDir    = Join-Path $RepoRoot "dist"
$ConfigFile = Join-Path $AppDir "config.go"
$SysoPath   = Join-Path $AppDir "rsrc_windows_amd64.syso"
$ExePath    = Join-Path $DistDir "CairnHelper.exe"
$VerPath    = Join-Path $DistDir "CairnHelper.version"
$LatestJson = Join-Path $DistDir "latest.json"
$SumsPath   = Join-Path $DistDir "SHA256SUMS.txt"

function Fail([string]$Message) {
    Write-Host "[ERROR] $Message" -ForegroundColor Red
    exit 1
}

function Resolve-GoExe {
    $cmd = Get-Command go -ErrorAction SilentlyContinue
    if ($cmd) { return $cmd.Source }
    $candidates = @(
        (Join-Path $env:LOCALAPPDATA "Programs\Go\bin\go.exe"),
        "C:\Program Files\Go\bin\go.exe",
        "D:\Go\bin\go.exe"
    )
    foreach ($p in $candidates) {
        if ($p -and (Test-Path $p)) { return $p }
    }
    Fail "未找到 go.exe，请确认已安装 Go 1.24+ 并加入 PATH"
}

# Read AppVersion from app/config.go
if (-not (Test-Path $ConfigFile)) {
    Fail "未找到 $ConfigFile"
}
$configText = Get-Content -Path $ConfigFile -Raw -Encoding UTF8
$verMatch = [regex]::Match($configText, 'AppVersion\s*=\s*"([^"]+)"')
if (-not $verMatch.Success) {
    Fail "无法从 $ConfigFile 解析 AppVersion"
}
$AppVersion = $verMatch.Groups[1].Value.Trim()
if ([string]::IsNullOrWhiteSpace($BuildTag)) {
    $BuildTag = Get-Date -Format "MMdd-HHmm"
}
$VerTag     = "v$AppVersion"
$VerDisplay = "$VerTag ($BuildTag)"
$ZipName    = "CairnHelper-$VerTag-windows-amd64.zip"
$ZipPath    = Join-Path $DistDir $ZipName
$SetupName             = "CairnHelper-Setup-$VerTag-windows-amd64.exe"
$SetupPath             = Join-Path $DistDir $SetupName
$SetupLatestName       = "CairnHelper-Setup-latest-windows-amd64.exe"
$SetupLatestPath       = Join-Path $DistDir $SetupLatestName
$SetupZipName          = "CairnHelper-Setup-$VerTag-windows-amd64.zip"
$SetupZipPath          = Join-Path $DistDir $SetupZipName
$SetupZipLatestName    = "CairnHelper-Setup-latest-windows-amd64.zip"
$SetupZipLatestPath    = Join-Path $DistDir $SetupZipLatestName
$DownloadURL               = "https://github.com/$GitHubRepo/releases/download/$VerTag/$ZipName"
$SetupDownloadURL          = "https://github.com/$GitHubRepo/releases/download/$VerTag/$SetupName"
$SetupLatestDownloadURL    = "https://github.com/$GitHubRepo/releases/latest/download/$SetupLatestName"
$SetupZipDownloadURL       = "https://github.com/$GitHubRepo/releases/download/$VerTag/$SetupZipName"
$SetupZipLatestDownloadURL = "https://github.com/$GitHubRepo/releases/latest/download/$SetupZipLatestName"

Write-Host "============================================================" -ForegroundColor Cyan
Write-Host " CairnHelper Pure-White Release Pipeline | $VerDisplay" -ForegroundColor Cyan
Write-Host " Mode: $(if ($DryRun) { 'DRY-RUN (local verify only)' } else { 'PUBLISH (' + $GitHubRepo + ')' })" -ForegroundColor Cyan
Write-Host "============================================================" -ForegroundColor Cyan

# ------------------------------------------------------------------
# [1/5] Pure-White Compliance Gate
# ------------------------------------------------------------------
Write-Host "`n[1/5] 运行纯白合规扫描门禁..." -ForegroundColor Yellow

# Build forbidden patterns dynamically so this script remains 100% pure-white when self-scanned.
$rules = @(
    @{ Name = "brand-pinyin";     Pattern = ("Cheng" + "xi") },
    @{ Name = "internal-repo";    Pattern = ("sk5" + "gate") },
    @{ Name = "thirdparty-core";  Pattern = ("mih" + "omo|sing-" + "box|open-" + "box|v2" + "ray|x" + "ray|\bcla" + "sh\b") },
    @{ Name = "private-path";     Pattern = ("D:\\AI" + "Router|C:\\Users\\ad" + "min|/Users/ad" + "min") },
    @{ Name = "deprecated-geoip"; Pattern = ("Geo" + "Lite2") }
)

$scanTargets = New-Object System.Collections.Generic.List[string]
$scanDirs = @($AppDir, $ScriptDir)
foreach ($d in $scanDirs) {
    if (Test-Path $d) {
        Get-ChildItem -Path $d -Recurse -File | Where-Object {
            $_.Extension -in @('.go', '.mod', '.manifest', '.ps1', '.cmd', '.md', '.txt', '.html', '.json')
        } | ForEach-Object { $scanTargets.Add($_.FullName) }
    }
}
$rootDocs = @("README.md", "使用说明.html", "使用说明.md", "start-helper.cmd", "build-and-sync.ps1")
foreach ($rd in $rootDocs) {
    $fp = Join-Path $RepoRoot $rd
    if (Test-Path $fp) { $scanTargets.Add($fp) }
}

$violations = New-Object System.Collections.Generic.List[string]
foreach ($file in $scanTargets) {
    $rel = $file.Substring($RepoRoot.Length + 1)
    foreach ($r in $rules) {
        $hits = Select-String -Path $file -Pattern $r.Pattern -CaseSensitive:$false -ErrorAction SilentlyContinue
        if ($hits) {
            foreach ($h in $hits) {
                $snippet = $h.Line.Trim()
                if ($snippet.Length -gt 100) { $snippet = $snippet.Substring(0, 100) + "..." }
                $violations.Add(("  [{0}] {1}:{2} -> {3}" -f $r.Name, $rel, $h.LineNumber, $snippet))
            }
        }
    }
}

if ($violations.Count -gt 0) {
    Write-Host "纯白合规扫描拦截到 $($violations.Count) 处违规：" -ForegroundColor Red
    foreach ($v in $violations) { Write-Host $v -ForegroundColor Red }
    Fail "纯白合规门禁未通过，已中止构建与发布。"
}
Write-Host ("  -> 纯白合规扫描通过：共检查 {0} 个源码与文档文件，0 违规。" -f $scanTargets.Count) -ForegroundColor Green

# SignPath Foundation open-source compliance guard (when public repo contains CODE_SIGNING_POLICY.md)
$codeSigningPolicyPath = Join-Path $RepoRoot "CODE_SIGNING_POLICY.md"
$readmePath            = Join-Path $RepoRoot "README.md"
if ((Test-Path $codeSigningPolicyPath) -and (Test-Path $readmePath)) {
    $readmeRaw = Get-Content -Path $readmePath -Raw -Encoding UTF8
    $requiredSignPathMarkers = @(
        "Free code signing provided by",
        "SignPath Foundation",
        "CODE_SIGNING_POLICY.md",
        "SECURITY.md"
    )
    $missingMarkers = @()
    foreach ($m in $requiredSignPathMarkers) {
        if ($readmeRaw -notmatch [regex]::Escape($m)) {
            $missingMarkers += $m
        }
    }
    if ($missingMarkers.Count -gt 0) {
        Fail ("SignPath 合规防呆门禁拦截：README.md 缺失必需声明（疑似被内部文档误覆盖）: " + ($missingMarkers -join ", "))
    }
    Write-Host "  -> SignPath 开源合规门禁通过：README.md 致谢声明与策略链接完整。" -ForegroundColor Green
}

if ($ComplianceOnly) {
    Write-Host "`n[ComplianceOnly] 纯白合规扫描已通过，跳过构建与打包。" -ForegroundColor Green
    exit 0
}

# ------------------------------------------------------------------
# [2/5] Quality Gate: go vet & go test
# ------------------------------------------------------------------
$GoExe = Resolve-GoExe
Push-Location $AppDir
try {
    Write-Host "`n[2/5] 运行质量门禁 (go vet & go test -count=1)..." -ForegroundColor Yellow
    & $GoExe vet ./...
    if ($LASTEXITCODE -ne 0) {
        Fail "go vet 失败 (exit=$LASTEXITCODE)"
    }
    & $GoExe test -count=1 ./...
    if ($LASTEXITCODE -ne 0) {
        Fail "go test 失败 (exit=$LASTEXITCODE)"
    }
    Write-Host "  -> go vet 与全量单元测试 100% 通过。" -ForegroundColor Green

    # ------------------------------------------------------------------
    # [3/5] Deterministic Build (Windows amd64 + PE resources + asInvoker, zero UPX)
    # ------------------------------------------------------------------
    Write-Host "`n[3/5] 确定性编译 dist\CairnHelper.exe ($VerDisplay, 零 UPX)..." -ForegroundColor Yellow
    if ($RegenerateRsrc -or (-not (Test-Path $SysoPath))) {
        Write-Host "  -> 生成 Windows PE 资源对象 (rsrc_windows_amd64.syso + asInvoker)..." -ForegroundColor Cyan
        & $GoExe run ./tools/genrsrc -out rsrc_windows_amd64.syso -ico assets/cairn.ico -manifest assets/CairnHelper.manifest
        if ($LASTEXITCODE -ne 0) {
            Fail "genrsrc 生成 PE 资源失败 (exit=$LASTEXITCODE)"
        }
    }
    if (-not (Test-Path $SysoPath)) {
        Fail "缺少 PE 资源文件 $SysoPath"
    }
    if (-not (Test-Path $DistDir)) {
        New-Item -ItemType Directory -Path $DistDir -Force | Out-Null
    }

    $prevCGO    = $env:CGO_ENABLED
    $prevGOOS   = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $env:CGO_ENABLED = "0"
    $env:GOOS        = "windows"
    $env:GOARCH      = "amd64"
    try {
        # No UPX packing; keep standard symbol stripping minimal to avoid AV heuristics.
        $ldflags = "-H=windowsgui -X main.AppBuildTag=$BuildTag"
        & $GoExe build -trimpath -ldflags $ldflags -o $ExePath .
        if ($LASTEXITCODE -ne 0) {
            Fail "go build 失败 (exit=$LASTEXITCODE)"
        }
    } finally {
        $env:CGO_ENABLED = $prevCGO
        $env:GOOS        = $prevGOOS
        $env:GOARCH      = $prevGOARCH
    }
} finally {
    Pop-Location
}

$exeInfo = Get-Item $ExePath
if ($exeInfo.Length -lt 1048576) {
    Fail "编译产物 CairnHelper.exe 体积异常 ($($exeInfo.Length) 字节 < 1MB)"
}
$verOut = (& $ExePath --version 2>&1 | Out-String).Trim()
if ($LASTEXITCODE -ne 0 -or ($verOut -notlike "*$VerTag*")) {
    Fail "产物 --version 自检失败 (exit=$LASTEXITCODE, out='$verOut', expected '$VerTag')"
}

$utf8NoBom = New-Object System.Text.UTF8Encoding($false)
$bundleVerPath = $VerPath
$dryRunStageDir = ""
if ($DryRun) {
    # -DryRun must NOT modify tracked dist\CairnHelper.version so working tree stays clean.
    $dryRunStageDir = Join-Path ([System.IO.Path]::GetTempPath()) ("cairn-release-dryrun-" + [System.Guid]::NewGuid().ToString("N"))
    New-Item -ItemType Directory -Path $dryRunStageDir -Force | Out-Null
    $bundleVerPath = Join-Path $dryRunStageDir "CairnHelper.version"
    [System.IO.File]::WriteAllText($bundleVerPath, $VerDisplay, $utf8NoBom)
} else {
    [System.IO.File]::WriteAllText($VerPath, $VerDisplay, $utf8NoBom)
}

$exeHash = (Get-FileHash -Path $ExePath -Algorithm SHA256).Hash.ToLowerInvariant()
Write-Host ("  -> 已生成 CairnHelper.exe ({0:N0} 字节, SHA256={1}, --version='{2}')" -f $exeInfo.Length, $exeHash, $verOut) -ForegroundColor Green

# Build zero-UAC single-file installer CairnHelper-Setup-v<Ver>-windows-amd64.exe
Write-Host "`n[3.5/5] 确定性编译无 UAC 单文件安装器 $SetupName (含完整零驱动漫游引擎)..." -ForegroundColor Yellow
$SetupDir        = Join-Path $AppDir "cmd\setup"
$SetupPayloadDir = Join-Path $SetupDir "payload"
$SetupSysoPath   = Join-Path $SetupDir "rsrc_windows_amd64.syso"

$EngineFiles = @(
    (Join-Path $DistDir "easytier-core.exe"),
    (Join-Path $DistDir "Packet.dll"),
    (Join-Path $DistDir "wintun.dll")
)
foreach ($ef in $EngineFiles) {
    if (-not (Test-Path $ef)) {
        Fail "缺少漫游引擎组件，无法构建完整安装器与绿色包: $ef"
    }
}
$SetupPayloadFiles = @(
    (Join-Path $SetupPayloadDir "CairnHelper.exe"),
    (Join-Path $SetupPayloadDir "easytier-core.exe"),
    (Join-Path $SetupPayloadDir "Packet.dll"),
    (Join-Path $SetupPayloadDir "wintun.dll")
)

Push-Location $AppDir
try {
    New-Item -ItemType Directory -Path $SetupPayloadDir -Force | Out-Null
    Copy-Item -Path $ExePath -Destination (Join-Path $SetupPayloadDir "CairnHelper.exe") -Force
    foreach ($ef in $EngineFiles) {
        Copy-Item -Path $ef -Destination (Join-Path $SetupPayloadDir (Split-Path -Leaf $ef)) -Force
    }
    & $GoExe run ./tools/genrsrc -out cmd/setup/rsrc_windows_amd64.syso -ico assets/cairn.ico -manifest assets/CairnHelper.manifest
    if ($LASTEXITCODE -ne 0) {
        Fail "genrsrc 生成安装器 PE 资源失败 (exit=$LASTEXITCODE)"
    }

    $prevCGO    = $env:CGO_ENABLED
    $prevGOOS   = $env:GOOS
    $prevGOARCH = $env:GOARCH
    $env:CGO_ENABLED = "0"
    $env:GOOS        = "windows"
    $env:GOARCH      = "amd64"
    try {
        $setupLdflags = "-H=windowsgui -X main.setupBuildTag=$BuildTag"
        & $GoExe build -tags setup_embed -trimpath -ldflags $setupLdflags -o $SetupPath ./cmd/setup
        if ($LASTEXITCODE -ne 0) {
            Fail "go build CairnHelper-Setup 失败 (exit=$LASTEXITCODE)"
        }
    } finally {
        $env:CGO_ENABLED = $prevCGO
        $env:GOOS        = $prevGOOS
        $env:GOARCH      = $prevGOARCH
    }
} finally {
    Pop-Location
    foreach ($pf in $SetupPayloadFiles) {
        if (Test-Path $pf) { Remove-Item -Path $pf -Force -ErrorAction SilentlyContinue }
    }
    if (Test-Path $SetupSysoPath) { Remove-Item -Path $SetupSysoPath -Force -ErrorAction SilentlyContinue }
}

$setupInfo = Get-Item $SetupPath
$minExpectedSetupSize = $exeInfo.Length + (Get-Item (Join-Path $DistDir "easytier-core.exe")).Length + (Get-Item (Join-Path $DistDir "Packet.dll")).Length + (Get-Item (Join-Path $DistDir "wintun.dll")).Length
if ($setupInfo.Length -lt $minExpectedSetupSize) {
    Fail "安装器体积异常 ($($setupInfo.Length) < $minExpectedSetupSize)，疑似未内嵌完整漫游引擎"
}
$setupVerOut = (& $SetupPath --version 2>&1 | Out-String).Trim()
if ($LASTEXITCODE -ne 0 -or ($setupVerOut -notlike "*$VerTag*")) {
    Fail "安装器 --version 自检失败 (exit=$LASTEXITCODE, out='$setupVerOut', expected '$VerTag')"
}
$setupHash = (Get-FileHash -Path $SetupPath -Algorithm SHA256).Hash.ToLowerInvariant()
Write-Host ("  -> 已生成单文件安装器: {0} ({1:N0} 字节, SHA256={2}, --version='{3}')" -f $SetupName, $setupInfo.Length, $setupHash, $setupVerOut) -ForegroundColor Green

Copy-Item -Path $SetupPath -Destination $SetupLatestPath -Force
$setupLatestHash = (Get-FileHash -Path $SetupLatestPath -Algorithm SHA256).Hash.ToLowerInvariant()
if ($setupLatestHash -ne $setupHash) {
    Fail "永久固定名安装器校验不一致 ($SetupLatestName=$setupLatestHash != $SetupName=$setupHash)"
}
Write-Host ("  -> 已生成永久固定名安装器副本: {0} (SHA256={1})" -f $SetupLatestName, $setupLatestHash) -ForegroundColor Green

# Package manual-download setup zip (contains unmodified Setup .exe + pure-white 使用说明.txt)
$setupZipStageDir = Join-Path ([System.IO.Path]::GetTempPath()) ("cairn-setup-zip-" + [System.Guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $setupZipStageDir -Force | Out-Null
try {
    $setupZipReadme = Join-Path $setupZipStageDir "使用说明.txt"
    $setupZipReadmeText = @"
成蹊电脑助手（CairnHelper）$VerTag Windows 安装说明
==================================================

1. 安装步骤
   - 请先将本压缩包完整解压到任意文件夹。
   - 双击运行 $SetupName，按提示完成安装（无需管理员权限）。

2. 浏览器或系统安全提示说明
   - 如浏览器下载时提示安全确认，点击「保留」即可。
   - 如 Windows SmartScreen 弹出「Windows 已保护你的电脑」，点击「更多信息」→「仍要运行」即可继续安装。

3. 官方校验与发布页
   - 安装器 SHA-256：$setupHash
   - 官方发布页：https://github.com/$GitHubRepo/releases/tag/$VerTag
"@
    [System.IO.File]::WriteAllText($setupZipReadme, $setupZipReadmeText, $utf8NoBom)
    if (Test-Path $SetupZipPath) {
        Remove-Item -Path $SetupZipPath -Force
    }
    Compress-Archive -Path @($SetupPath, $setupZipReadme) -DestinationPath $SetupZipPath -CompressionLevel Optimal -Force
} finally {
    if (Test-Path $setupZipStageDir) {
        Remove-Item -Path $setupZipStageDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
$setupZipInfo = Get-Item $SetupZipPath
$setupZipHash = (Get-FileHash -Path $SetupZipPath -Algorithm SHA256).Hash.ToLowerInvariant()
Copy-Item -Path $SetupZipPath -Destination $SetupZipLatestPath -Force
$setupZipLatestHash = (Get-FileHash -Path $SetupZipLatestPath -Algorithm SHA256).Hash.ToLowerInvariant()
if ($setupZipLatestHash -ne $setupZipHash) {
    Fail "永久固定名安装器压缩包校验不一致 ($SetupZipLatestName=$setupZipLatestHash != $SetupZipName=$setupZipHash)"
}
Write-Host ("  -> 已生成手动下载安装器压缩包: {0} ({1:N0} 字节, SHA256={2})" -f $SetupZipName, $setupZipInfo.Length, $setupZipHash) -ForegroundColor Green

# ------------------------------------------------------------------
# [4/5] Package Zip, SHA-256 & Standard latest.json
# ------------------------------------------------------------------
Write-Host "`n[4/5] 打包绿色压缩包与生成标准 latest.json..." -ForegroundColor Yellow

# Pure-white public release bundle includes CairnHelper.exe + full zero-driver roaming engine + version + user docs
# (never bundles legacy root .ps1 helper scripts).
$bundleFiles = @(
    $ExePath,
    (Join-Path $DistDir "easytier-core.exe"),
    (Join-Path $DistDir "Packet.dll"),
    (Join-Path $DistDir "wintun.dll"),
    $bundleVerPath,
    (Join-Path $RepoRoot "使用说明.html"),
    (Join-Path $RepoRoot "README.md")
)
foreach ($bf in $bundleFiles) {
    if (-not (Test-Path $bf)) {
        Fail "打包缺少必要文件: $bf"
    }
}

if (Test-Path $ZipPath) {
    Remove-Item -Path $ZipPath -Force
}
try {
    Compress-Archive -Path $bundleFiles -DestinationPath $ZipPath -CompressionLevel Optimal -Force
} finally {
    if ($dryRunStageDir -and (Test-Path $dryRunStageDir)) {
        Remove-Item -Path $dryRunStageDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}

# Verify zip contains all 4 required runtime binaries/DLLs
Add-Type -AssemblyName System.IO.Compression.FileSystem
$zipArchive = [System.IO.Compression.ZipFile]::OpenRead($ZipPath)
try {
    $entryNames = @($zipArchive.Entries | ForEach-Object { $_.Name })
    foreach ($reqEntry in @("CairnHelper.exe", "easytier-core.exe", "Packet.dll", "wintun.dll")) {
        if ($entryNames -notcontains $reqEntry) {
            Fail "绿色包校验失败：缺少必需组件 $reqEntry"
        }
    }
} finally {
    $zipArchive.Dispose()
}

$zipInfo = Get-Item $ZipPath
$zipHash = (Get-FileHash -Path $ZipPath -Algorithm SHA256).Hash.ToLowerInvariant()
$updatedAt = (Get-Date).ToUniversalTime().ToString("yyyy-MM-ddTHH:mm:ssZ")

# Write SHA256SUMS.txt
$sumsText = "$zipHash  $ZipName`n$setupHash  $SetupName`n$setupLatestHash  $SetupLatestName`n$setupZipHash  $SetupZipName`n$setupZipLatestHash  $SetupZipLatestName`n$exeHash  CairnHelper.exe`n"
[System.IO.File]::WriteAllText($SumsPath, $sumsText, $utf8NoBom)

# Write latest.json aligned 100% with app/self_update.go RouterHelperMeta semantics:
#   sha256 / size_bytes describe CairnHelper.exe (for binary self-update verification),
#   while zip_* fields describe the downloadable release archive.
$manifestObj = [ordered]@{
    ok                            = $true
    available                     = $true
    filename                      = "CairnHelper.exe"
    version                       = $VerTag
    version_display               = $VerDisplay
    min_core_version              = "1.0.0"
    sha256                        = $exeHash
    size_bytes                    = [int64]$exeInfo.Length
    zip_filename                  = $ZipName
    zip_sha256                    = $zipHash
    zip_size_bytes                = [int64]$zipInfo.Length
    zip_download_url              = $DownloadURL
    setup_filename                = $SetupName
    setup_sha256                  = $setupHash
    setup_size_bytes              = [int64]$setupInfo.Length
    setup_download_url            = $SetupDownloadURL
    setup_latest_filename         = $SetupLatestName
    setup_latest_download_url     = $SetupLatestDownloadURL
    setup_zip_filename            = $SetupZipName
    setup_zip_sha256              = $setupZipHash
    setup_zip_size_bytes          = [int64]$setupZipInfo.Length
    setup_zip_download_url        = $SetupZipDownloadURL
    setup_zip_latest_filename     = $SetupZipLatestName
    setup_zip_latest_download_url = $SetupZipLatestDownloadURL
    updated_at                    = $updatedAt
    download_url                  = $DownloadURL
}
$manifestJson = ($manifestObj | ConvertTo-Json -Depth 4) + "`n"
[System.IO.File]::WriteAllText($LatestJson, $manifestJson, $utf8NoBom)

# Self-verify latest.json contract
$parsed = Get-Content -Path $LatestJson -Raw -Encoding UTF8 | ConvertFrom-Json
if (-not $parsed.ok -or -not $parsed.available -or $parsed.version -ne $VerTag -or $parsed.min_core_version -ne "1.0.0" -or $parsed.sha256 -ne $exeHash -or $parsed.size_bytes -ne [int64]$exeInfo.Length -or $parsed.zip_sha256 -ne $zipHash -or $parsed.zip_size_bytes -ne [int64]$zipInfo.Length -or $parsed.zip_filename -ne $ZipName -or $parsed.zip_download_url -ne $DownloadURL -or $parsed.setup_filename -ne $SetupName -or $parsed.setup_sha256 -ne $setupHash -or $parsed.setup_size_bytes -ne [int64]$setupInfo.Length -or $parsed.setup_download_url -ne $SetupDownloadURL -or $parsed.setup_latest_filename -ne $SetupLatestName -or $parsed.setup_latest_download_url -ne $SetupLatestDownloadURL -or $parsed.setup_zip_filename -ne $SetupZipName -or $parsed.setup_zip_sha256 -ne $setupZipHash -or $parsed.setup_zip_size_bytes -ne [int64]$setupZipInfo.Length -or $parsed.setup_zip_download_url -ne $SetupZipDownloadURL -or $parsed.setup_zip_latest_filename -ne $SetupZipLatestName -or $parsed.setup_zip_latest_download_url -ne $SetupZipLatestDownloadURL -or $parsed.download_url -ne $DownloadURL) {
    Fail "latest.json 契约校验失败"
}

Write-Host ("  -> 已生成绿色包: {0} ({1:N0} 字节, SHA256={2})" -f $ZipName, $zipInfo.Length, $zipHash) -ForegroundColor Green
Write-Host ("  -> 已生成清单:   dist\latest.json (download_url={0})" -f $DownloadURL) -ForegroundColor Green

# ------------------------------------------------------------------
# [5/5] Publish or DryRun Exit
# ------------------------------------------------------------------
if ($DryRun) {
    Write-Host "`n[5/5] -DryRun 模式完成：纯白扫描、单测、编译、绿色包与 latest.json 全部校验通过，未推送 GitHub。" -ForegroundColor Green
    exit 0
}

$ghCmd = Get-Command gh -ErrorAction SilentlyContinue
if (-not $ghCmd) {
    Fail "未找到 gh CLI，无法自动发布到 GitHub Release（可先用 -DryRun 完成本地打包）"
}

Write-Host "`n[5/5] 发布至 GitHub Release ($GitHubRepo / $VerTag)..." -ForegroundColor Yellow
$releaseNotes = "CairnHelper $VerDisplay pure-white Windows amd64 release.`n`n- SHA-256 ($SetupZipName): $setupZipHash`n- SHA-256 ($SetupZipLatestName): $setupZipLatestHash`n- SHA-256 ($ZipName): $zipHash`n- SHA-256 ($SetupName): $setupHash`n- SHA-256 ($SetupLatestName): $setupLatestHash`n- SHA-256 (CairnHelper.exe): $exeHash`n`nFree code signing provided by [SignPath.io](https://signpath.io), certificate by [SignPath Foundation](https://signpath.org)."
& $ghCmd.Source release create $VerTag $ZipPath $SetupPath $SetupLatestPath $SetupZipPath $SetupZipLatestPath $LatestJson $SumsPath --repo $GitHubRepo --title "CairnHelper $VerTag" --notes $releaseNotes
if ($LASTEXITCODE -ne 0) {
    Fail "gh release create 失败 (exit=$LASTEXITCODE)"
}
Write-Host "  -> 已成功发布至 https://github.com/$GitHubRepo/releases/tag/$VerTag" -ForegroundColor Green
Write-Host "`n[NEXT STEP] 更新 cairnos-github/desktop latest.json 并同步 COS 后，一键运行发版后串联脚本：" -ForegroundColor Cyan
Write-Host "  powershell -NoProfile -ExecutionPolicy Bypass -File ..\post-release-sync.ps1" -ForegroundColor White
