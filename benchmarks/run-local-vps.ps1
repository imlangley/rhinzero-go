<#
.SYNOPSIS
  Cross-compile the local-only Go benchmark, upload it to an isolated VPS
  directory, execute it serially under nice/GOMAXPROCS=2, and collect evidence.
.DESCRIPTION
  Run only after every benchmark writer has finished. This Windows driver does
  cross-compilation only and never runs tests/benchmarks locally. It reuses
  deploy/update.ps1's SSH helpers; it never calls the deploy engine and never
  reads .env, cookies, session, live config or production data.
.PARAMETER ConfigPath
  Non-secret deploy config used only for host/user/sshPort/identityFile.
.PARAMETER OutputRoot
  Local parent for downloaded evidence. Defaults to benchmarks/results.
.EXAMPLE
  pwsh -NoProfile -File benchmarks/run-local-vps.ps1
#>
param(
    [string]$ConfigPath = (Join-Path $PSScriptRoot '../deploy/update.local.json'),
    [string]$OutputRoot = (Join-Path $PSScriptRoot 'results')
)

$ErrorActionPreference = 'Stop'
$benchRepoPath = Join-Path $PSScriptRoot '..'
if (-not (Test-Path -LiteralPath $benchRepoPath -PathType Container)) { throw 'repository not found' }
$benchRepo = (Resolve-Path -LiteralPath $benchRepoPath).ProviderPath
$benchConfigPath = [System.IO.Path]::GetFullPath($ConfigPath)
$benchOutputRoot = [System.IO.Path]::GetFullPath($OutputRoot)
$benchLibrary = Join-Path $benchRepo 'deploy/update.ps1'
if (-not (Test-Path -LiteralPath $benchLibrary -PathType Leaf)) { throw 'deploy library not found' }
. $benchLibrary -Library

$benchStamp = (Get-Date).ToUniversalTime().ToString('yyyyMMddTHHmmssZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0, 8)
$benchStage = $null
$benchRemoteDir = $null
$benchResults = $null
$benchPhase = 'init'
$benchRemotePrepared = $false
$benchDownloaded = $false
$benchFailure = $null
$benchRemoteResult = $null
$benchConfig = $null
$benchUtf8 = [System.Text.UTF8Encoding]::new($false)
$benchSavedEnv = @{}
foreach ($name in @('GOOS', 'GOARCH', 'CGO_ENABLED', 'GOMAXPROCS', 'GOMEMLIMIT', 'GOTOOLCHAIN',
    'GOPROXY', 'GOSUMDB', 'GOFLAGS', 'GOWORK', 'GOENV')) {
    $benchSavedEnv[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}
$benchFixtureName = 'local_bench_test.go'
$benchKnownTests = @(
    'TestSplitMemeText', 'TestStickerPlainWithoutPipe', 'TestStickerSingleTextRendersBottomMeme',
    'TestStickerSingleTextNonImageStaysPlain', 'TestMemePipeFormsStillRender',
    'TestStickerPipeRendersMeme', 'TestSmemeRequiresText', 'TestSmemePipeStillWorks',
    'TestBenchCommandInventory', 'TestBenchToolInventory')
$benchReportTests = @('TestLocalMetaProvenance', 'TestBenchCommandInventory', 'TestBenchToolInventory')
$benchScope = @(':(glob)internal/**/*.go', ':(glob)benchmarks/report/*.go',
    ':(glob)benchmarks/**/*.mjs', ':(glob)benchmarks/*.ps1', ':(glob)benchmarks/*.sh',
    'go.mod', 'go.sum', 'deploy/update.ps1')
# Approved mixed-source exceptions: these reviewed modules are CRLF locally
# but LF on the VPS. Every other allowlisted module must match exact local bytes.
$benchReviewedLfExceptions = [ordered]@{
    'services/ai/aiToolRegistry.js' = '2880780410d8011e24a16cfb54f1d66d62774d0c5a506192fdd571133e0e4e2b'
    'services/ai/aiCommandPolicy.js' = 'c27c598760a92a38a8fc9a8acbcfba117dedaa5f741bda2e97171462fb9c26a6'
    'helpers/Events/downloader/formatting.js' = 'c86d1e0460bb23c492bfdbdf2bcce0ffda5ae229719412627fc8b2a40b7c413b'
    'toolkit/db/sqliteClient.js' = '57e7b9e90ac49367e43b470412c49324a3be10539c46f4d6fa0cdc93d99332ac'
}

function Get-BenchTextHash {
    param([string]$Text)
    return [Convert]::ToHexString([System.Security.Cryptography.SHA256]::HashData(
        [System.Text.Encoding]::UTF8.GetBytes($Text))).ToLowerInvariant()
}

function Get-BenchNames {
    param([string]$Source)
    $names = @()
    foreach ($match in [regex]::Matches($Source, '(?m)^func\s+(Test[A-Za-z0-9_]*|Benchmark[A-Za-z0-9_]*)\s*\(')) {
        $names += $match.Groups[1].Value
    }
    return @($names | Sort-Object -Unique)
}

# Hash the exact bytes compiled. Per-file hashes, the registry and the dirty
# diff hash are sufficient provenance; no source body or secret is embedded.
function Get-BenchSource {
    param([string[]]$PackagePaths)
    $paths = [System.Collections.Generic.SortedSet[string]]::new([System.StringComparer]::Ordinal)
    foreach ($path in ((Get-Git @('ls-files', '--', ':(glob)internal/**/*.go', ':(glob)benchmarks/report/*.go')) -split "`n")) {
        if ($path) { [void]$paths.Add($path.TrimEnd("`r")) }
    }
    foreach ($packagePath in @($PackagePaths)) {
        $directory = Join-Path $benchRepo $packagePath
        if (-not (Test-Path -LiteralPath $directory -PathType Container)) { throw "package missing: $packagePath" }
        foreach ($file in Get-ChildItem -LiteralPath $directory -Filter '*.go' -File) { [void]$paths.Add("$packagePath/$($file.Name)") }
    }
    foreach ($path in @('go.mod', 'go.sum', 'deploy/update.ps1',
        'benchmarks/run-local-vps.ps1', 'benchmarks/run-local-vps.sh', 'benchmarks/node/nonmedia.mjs')) {
        [void]$paths.Add($path)
    }
    $hashes = [ordered]@{}
    foreach ($path in $paths) {
        $full = Join-Path $benchRepo $path
        $hashes[$path] = if (Test-Path -LiteralPath $full -PathType Leaf) {
            (Get-FileHash -LiteralPath $full -Algorithm SHA256).Hash.ToLowerInvariant()
        } else { $null }
    }
    $head = Get-Git @('rev-parse', 'HEAD')
    $diff = Get-Git (@('--no-pager', 'diff', '--no-ext-diff', '--no-textconv', '--binary', 'HEAD', '--') + $benchScope) -Raw
    $status = Get-Git (@('status', '--porcelain=v1', '--untracked-files=normal', '--') + $benchScope) -Raw
    return [ordered]@{
        go_head = $head
        module_hashes = $hashes
        source_snapshot_sha256 = Get-BenchTextHash ($head + ($hashes | ConvertTo-Json -Depth 5 -Compress))
        dirty_diff_sha256 = Get-BenchTextHash $diff
        dirty_diff_encoding = 'UTF-8 of scoped git stdout; per-file hashes above are authoritative'
        dirty_status = @($status -split "`n" | Where-Object { $_ })
    }
}

function ConvertTo-BenchSlug {
    param([string]$Path)
    return ($Path -replace '^internal/', '' -replace '/', '-')
}

# Extract only the rel values from the inspected nonmedia.mjs allowlist blocks.
# Roots and exact file paths are explicit; only .js sibling files are hashed.
# No unreviewed path is accepted, and no sibling file content is copied into
# the stage manifest.
function New-BenchReviewedHashes {
    param([string]$NodeSourceFile, [string]$SiblingRoot, [string]$ManifestPath)
    $source = [System.IO.File]::ReadAllText($NodeSourceFile, $benchUtf8)
    $roots = @('services/games/', 'services/personal/', 'services/ai/', 'toolkit/utils/',
        'toolkit/ai/', 'toolkit/downloaders/', 'helpers/Events/downloader/')
    $exactFiles = @('toolkit/db/sqliteClient.js', 'connection/nodeSqlite.js', 'toolkit/instancePaths.js')
    $rels = @()
    foreach ($blockName in @('MODULE_SPECS', 'GAME_HTML_SPECS')) {
        $block = [regex]::Match($source,
            "const\s+$blockName\s*=\s*\[(.*?)\]\s*;", [System.Text.RegularExpressions.RegexOptions]::Singleline)
        if (-not $block.Success) { throw "nonmedia allowlist block missing: $blockName" }
        foreach ($match in [regex]::Matches($block.Groups[1].Value, 'rel:\s*"([^"]+)"')) {
            $rel = $match.Groups[1].Value
            if ([string]::IsNullOrWhiteSpace($rel) -or $rel.StartsWith('/') -or
                $rel.Contains('..') -or $rel.Contains('\') -or -not $rel.EndsWith('.js')) {
                throw "invalid reviewed module path: $rel"
            }
            $allowed = $false
            foreach ($root in $roots) { if ($rel.StartsWith($root)) { $allowed = $true; break } }
            if (-not $allowed -and $exactFiles -contains $rel) { $allowed = $true }
            if (-not $allowed) { throw "reviewed module path not allowlisted: $rel" }
            if ($rels -contains $rel) { throw "duplicate reviewed module path: $rel" }
            $rels += $rel
        }
    }
    if ($rels.Count -eq 0) { throw 'nonmedia allowlist has no reviewed modules' }
    foreach ($exceptionPath in $benchReviewedLfExceptions.Keys) {
        if ($rels -notcontains $exceptionPath) { throw "reviewed LF exception is not allowlisted: $exceptionPath" }
    }
    if (-not (Test-Path -LiteralPath $SiblingRoot -PathType Container)) { throw "sibling root missing: $SiblingRoot" }
    $modules = @()
    $moduleHashes = [ordered]@{}
    $moduleExpected = [ordered]@{}
    $moduleNormalizations = [ordered]@{}
    $strictUtf8 = [System.Text.UTF8Encoding]::new($false, $true)
    foreach ($rel in $rels) {
        $full = Join-Path $SiblingRoot $rel
        if (-not (Test-Path -LiteralPath $full -PathType Leaf)) { throw "reviewed sibling module missing: $rel" }
        $bytes = [System.IO.File]::ReadAllBytes($full)
        $localDigest = [Convert]::ToHexString(
            [System.Security.Cryptography.SHA256]::HashData($bytes)).ToLowerInvariant()
        $expectedDigest = $localDigest
        $policy = 'none'
        if ($benchReviewedLfExceptions.Contains($rel)) {
            try {
                $text = $strictUtf8.GetString($bytes)
            } catch {
                throw "reviewed LF exception is not valid UTF-8: $rel"
            }
            $normalized = $text.Replace("`r`n", "`n")
            $normalizedDigest = Get-BenchTextHash $normalized
            $pinnedDigest = [string]$benchReviewedLfExceptions[$rel]
            if ($normalizedDigest -ne $pinnedDigest) {
                throw "reviewed LF exception hash mismatch: $rel expected $pinnedDigest got $normalizedDigest"
            }
            $expectedDigest = $pinnedDigest
            $policy = 'CRLF-to-LF reviewed equivalent'
        }
        $moduleHashes[$rel] = $localDigest
        $moduleExpected[$rel] = $expectedDigest
        $moduleNormalizations[$rel] = $policy
        $modules += [ordered]@{
            path = $rel
            sha256 = $expectedDigest
            local_bytes_sha256 = $localDigest
            normalization = $policy
        }
    }
    $siblingHead = ''
    try {
        $r = Invoke-Run @{ Exe = 'git'; Args = @('-C', $SiblingRoot, 'rev-parse', 'HEAD'); TimeoutSec = 60 }
        if (-not $r.TimedOut -and $r.ExitCode -eq 0) { $siblingHead = $r.StdOut.Trim() }
    } catch {
        $siblingHead = ''
    }
    $manifest = [ordered]@{ modules = @($modules) }
    [System.IO.File]::WriteAllText($ManifestPath, ($manifest | ConvertTo-Json -Depth 6) + "`n", $benchUtf8)
    $manifestHash = (Get-FileHash -LiteralPath $ManifestPath -Algorithm SHA256).Hash.ToLowerInvariant()
    $localNodeHash = (Get-FileHash -LiteralPath $NodeSourceFile -Algorithm SHA256).Hash.ToLowerInvariant()
    return [ordered]@{
        reviewed_module_hashes = $moduleHashes
        reviewed_module_expected_hashes = $moduleExpected
        reviewed_module_normalizations = $moduleNormalizations
        reviewed_module_count = $modules.Count
        reviewed_manifest_sha256 = $manifestHash
        reviewed_sibling_head = $siblingHead
        local_node_sha256 = $localNodeHash
    }
}

function Test-BenchTestName {
    param([string]$Name)
    return $Name -match '^[A-Za-z][A-Za-z0-9_]*$'
}

# Static fixture/registry check: fail before upload on an empty, duplicate or
# unanchored focused selector, or a binary set that does not exactly match the
# internal registry entries. No test/benchmark body is inferred from these names.
function Assert-BenchRegistry {
    param($Registry, [string]$Stage)
    if ($null -eq $Registry -or $Registry.Count -eq 0) { throw 'benchmark registry is empty' }
    $expected = @()
    foreach ($key in $Registry.Keys) {
        if ($key -eq 'report') { continue }
        $entry = $Registry[$key]
        if ($key -notmatch '^[A-Za-z0-9][A-Za-z0-9_-]*$') { throw "invalid package key: $key" }
        if ([string]$entry.package -notmatch '^\./internal/[A-Za-z0-9_./-]+$') { throw "invalid package path: $($entry.package)" }
        $selectors = @($entry.test_run) + @($entry.bench_run)
        if ($selectors.Count -eq 0) { throw "no focused selectors: $key" }
        foreach ($selector in $selectors) {
            if ([string]$selector -notmatch '^\^[A-Za-z0-9_./|$^]+$') { throw "unanchored selector: $key/$selector" }
        }
        $expected += "internal-$key.test"
    }
    if ($expected.Count -eq 0) { throw 'no internal benchmark packages' }
    $actual = @(Get-ChildItem -LiteralPath (Join-Path $Stage '.bin') -Filter 'internal*.test' -File |
        ForEach-Object { $_.Name } | Sort-Object)
    $expected = @($expected | Sort-Object)
    if ($actual.Count -eq 0) { throw 'zero internal test binaries were produced' }
    if ($actual.Count -ne $expected.Count -or ($actual -join "`n") -ne ($expected -join "`n")) {
        throw "internal binary set mismatch: expected [$($expected -join ', ')] actual [$($actual -join ', ')]"
    }
    foreach ($name in @('report.test', 'report')) {
        if (-not (Test-Path -LiteralPath (Join-Path $Stage ".bin/$name") -PathType Leaf)) { throw "missing reporter binary: $name" }
    }
}

# Remote wrapper: one JSON object on stdout; child output goes to runner.log so
# SSH stdout cannot accumulate a large test log. Payload bytes are verified
# before executability is added (Windows SCP drops the exec bit).
$benchRemoteSource = @'
import hashlib, json, os, re, subprocess, sys
from pathlib import Path

phase, raw_dir = sys.argv[1:3]
result = {"ok": False, "stage": phase, "remote_dir": raw_dir}
try:
    if not re.fullmatch(r"/tmp/rhinzero-local-bench-\d{8}T\d{6}Z-[a-f0-9]{8}", raw_dir):
        raise ValueError("invalid isolated stage")
    stage = Path(raw_dir)
    if phase == "prepare":
        stage.mkdir(mode=0o700, exist_ok=False)
        for name in (".bin", "node", "tmp", "results"):
            (stage / name).mkdir(mode=0o700)
        (stage / "results" / "run-status.json").write_text(
            json.dumps({"status": "prepared", "events": []}) + "\n", encoding="utf-8")
        result["ok"] = True
    elif phase == "run":
        if stage.is_symlink() or not stage.is_dir():
            raise ValueError("stage is missing or a symlink")
        manifest = stage / "payload-manifest.json"
        if manifest.is_symlink() or hashlib.sha256(manifest.read_bytes()).hexdigest() != sys.argv[3]:
            raise ValueError("payload manifest hash mismatch")
        payload = json.loads(manifest.read_text(encoding="utf-8"))
        for relative, expected in payload.items():
            if not re.fullmatch(r"(?:\.bin/internal-[A-Za-z0-9_-]+\.test|\.bin/report(?:\.test)?|node/nonmedia\.mjs|node/reviewed-hashes\.json|run-local-vps\.sh|local-meta\.json)", relative):
                raise ValueError("unexpected payload path: " + relative)
            path = stage / relative
            if path.is_symlink() or hashlib.sha256(path.read_bytes()).hexdigest() != expected:
                raise ValueError("payload hash mismatch: " + relative)
            if relative.startswith(".bin/") or relative == "run-local-vps.sh":
                path.chmod(0o700)
        clean = ["/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "HOME=" + raw_dir,
                 "TMPDIR=" + raw_dir + "/tmp", "GOMAXPROCS=2", "GOMEMLIMIT=160MiB",
                 "BENCH_LOCAL=1", "BENCH_RUNS=3", "BENCH_OUT=" + raw_dir + "/results",
                 "V1_ROOT=/opt/rhinzero", "/usr/bin/nice", "-n", "19",
                 "/bin/bash", str(stage / "run-local-vps.sh")]
        with (stage / "results" / "runner.log").open("wb") as log:
            child = subprocess.run(clean, cwd=stage, stdout=log, stderr=subprocess.STDOUT, check=False)
        result.update(ok=child.returncode == 0, exit_code=child.returncode,
                      status="complete" if child.returncode == 0 else "failed")
    else:
        raise ValueError("unknown phase")
except Exception as error:
    result["error"] = str(error)
print(json.dumps(result, separators=(",", ":")))
sys.exit(0 if result["ok"] else 1)
'@

try {
    if ([string]::IsNullOrWhiteSpace($env:LOCALAPPDATA)) { throw 'LOCALAPPDATA is not set' }
    $benchTempRoot = Join-Path $env:LOCALAPPDATA 'Temp/opencode'
    if (-not (Test-Path -LiteralPath $benchTempRoot -PathType Container)) { throw 'approved temp directory not found' }
    $benchStage = Join-Path $benchTempRoot "rhinzero-local-bench-$benchStamp"
    $benchRemoteDir = "/tmp/rhinzero-local-bench-$benchStamp"
    $benchResults = Join-Path $benchOutputRoot "vps-local-$benchStamp"
    if ((Test-Path -LiteralPath $benchStage) -or (Test-Path -LiteralPath $benchResults)) { throw 'stage/results already exist' }

    $benchConfig = Read-Config -Path $benchConfigPath
    foreach ($required in @('go.mod', 'benchmarks/run-local-vps.sh', 'benchmarks/node/nonmedia.mjs', 'benchmarks/report')) {
        if (-not (Test-Path -LiteralPath (Join-Path $benchRepo $required))) { throw "required harness path missing: $required" }
    }
    $benchInternal = Join-Path $benchRepo 'internal'
    if (-not (Test-Path -LiteralPath $benchInternal -PathType Container)) { throw 'internal packages missing' }
    $benchPackages = @(Get-ChildItem -LiteralPath $benchInternal -Filter $benchFixtureName -File -Recurse |
        ForEach-Object { [System.IO.Path]::GetRelativePath($benchRepo, $_.DirectoryName).Replace('\', '/') } |
        Sort-Object -Unique)
    if ($benchPackages.Count -eq 0) { throw 'no internal/*/local_bench_test.go packages; reconcile benchmark lanes first' }

    New-Item -ItemType Directory -Path $benchStage | Out-Null
    foreach ($name in @('.bin', 'node', 'logs')) { New-Item -ItemType Directory -Path (Join-Path $benchStage $name) | Out-Null }
    foreach ($relative in @('run-local-vps.sh', 'node/nonmedia.mjs')) {
        $source = Join-Path $benchRepo "benchmarks/$relative"
        if (-not (Test-Path -LiteralPath $source -PathType Leaf)) { throw "runner source missing: benchmarks/$relative" }
        $dest = Join-Path $benchStage $relative
        if ($relative -eq 'run-local-vps.sh') {
            $text = [System.IO.File]::ReadAllText($source, $benchUtf8).Replace("`r`n", "`n")
            [System.IO.File]::WriteAllText($dest, $text, $benchUtf8)
        } else {
            Copy-Item -LiteralPath $source -Destination $dest -Force
        }
        if (-not (Test-Path -LiteralPath $dest -PathType Leaf)) { throw "staged runner missing: $relative" }
    }
    $benchSiblingRoot = [System.IO.Path]::GetFullPath((Join-Path $benchRepo '../rhinzero'))
    $benchReviewedManifest = Join-Path $benchStage 'node/reviewed-hashes.json'
    $benchReviewed = New-BenchReviewedHashes (Join-Path $benchRepo 'benchmarks/node/nonmedia.mjs') $benchSiblingRoot $benchReviewedManifest
    $benchSource = Get-BenchSource $benchPackages
    $benchSource.reviewed_module_hashes = $benchReviewed.reviewed_module_hashes
    $benchSource.reviewed_module_expected_hashes = $benchReviewed.reviewed_module_expected_hashes
    $benchSource.reviewed_module_normalizations = $benchReviewed.reviewed_module_normalizations
    $benchSource.reviewed_module_count = $benchReviewed.reviewed_module_count
    $benchSource.reviewed_manifest_sha256 = $benchReviewed.reviewed_manifest_sha256
    $benchSource.reviewed_sibling_head = $benchReviewed.reviewed_sibling_head
    $benchSource.local_node_sha256 = $benchReviewed.local_node_sha256
    $benchSource.script_normalization = 'run-local-vps.sh staged as UTF-8 no BOM with CRLF normalized to LF; node/nonmedia.mjs copied exact bytes; payload manifest hashes staged bytes'

    $benchPhase = 'cross-compile'
    $benchBuildEnv = @{ GOOS = 'linux'; GOARCH = 'amd64'; CGO_ENABLED = '0'; GOMAXPROCS = '2';
        GOMEMLIMIT = '160MiB'; GOTOOLCHAIN = 'local'; GOPROXY = 'off'; GOSUMDB = 'off';
        GOFLAGS = ''; GOWORK = 'off'; GOENV = 'off' }
    foreach ($name in $benchBuildEnv.Keys) { [Environment]::SetEnvironmentVariable($name, $benchBuildEnv[$name], 'Process') }
    $version = Invoke-Run @{ Exe = 'go'; Args = @('version'); WorkDir = $benchRepo; TimeoutSec = 60 }
    if ($version.TimedOut -or $version.ExitCode -ne 0) { throw 'go version failed; prepend the pinned Go 1.27.4 bin to PATH' }
    $versionText = $version.StdOut.Trim()
    if ($versionText -notmatch 'go([0-9]+)\.([0-9]+)\.([0-9]+)') {
        throw "cannot parse go version: $versionText"
    }
    $goMajor = [int]$Matches[1]
    $goMinor = [int]$Matches[2]
    $goPatch = [int]$Matches[3]
    if ($goMajor -lt 1 -or ($goMajor -eq 1 -and ($goMinor -lt 27 -or ($goMinor -eq 27 -and $goPatch -lt 4)))) {
        throw "Go >= 1.27.4 is required for this repository (found $versionText); prepend the pinned Go 1.27.4 bin to PATH"
    }

    $benchRegistry = [ordered]@{}
    foreach ($packagePath in $benchPackages) {
        $slug = ConvertTo-BenchSlug $packagePath
        $outFile = Join-Path $benchStage ".bin/internal-$slug.test"
        $args = @('test', '-c', '-vet=off', '-mod=readonly', '-trimpath', '-p', '1', '-o', $outFile, "./$packagePath")
        $build = Invoke-Run @{ Exe = 'go'; Args = $args; WorkDir = $benchRepo; TimeoutSec = 1800; Priority = $true }
        $logPath = Join-Path $benchStage "logs/$slug.build.log"
        [System.IO.File]::WriteAllText($logPath, $build.StdOut + $build.StdErr, $benchUtf8)
        if ($build.TimedOut -or $build.ExitCode -ne 0 -or -not (Test-Path -LiteralPath $outFile -PathType Leaf)) {
            throw "cross-compile failed: $packagePath; inspect $logPath"
        }
        $names = @()
        foreach ($file in Get-ChildItem -LiteralPath (Join-Path $benchRepo $packagePath) -Filter '*_test.go' -File) {
            $names += Get-BenchNames ([System.IO.File]::ReadAllText($file.FullName, $benchUtf8))
        }
        $tests = [System.Collections.Generic.SortedSet[string]]::new([System.StringComparer]::Ordinal)
        if ($names | Where-Object { $_.StartsWith('TestLocal') }) { [void]$tests.Add('^TestLocal') }
        foreach ($name in $benchKnownTests) {
            if (($names -contains $name) -and (Test-BenchTestName $name)) { [void]$tests.Add("^$name`$") }
        }
        if ($tests.Count -eq 0) {
            # No focused local test exists in this package. Run one stable
            # existing package test as a short gate; gated matrix/inventory tests
            # and TestMain are not suitable. Benchmarks remain skipped if it fails.
            $fallback = @($names | Where-Object {
                $_.StartsWith('Test') -and $_.StartsWith('TestLocal') -eq $false -and
                $_ -ne 'TestMain' -and $_ -notmatch '^TestBench'
            })
            if ($fallback.Count -gt 0) { [void]$tests.Add("^$($fallback[0])`$") }
        }
        $benches = [System.Collections.Generic.SortedSet[string]]::new([System.StringComparer]::Ordinal)
        foreach ($name in ($names | Where-Object { $_.StartsWith('BenchmarkLocal') })) {
            if (Test-BenchTestName $name) { [void]$benches.Add("^$name`$") }
        }
        $benchRegistry[$slug] = [ordered]@{
            package = "./$packagePath"
            test_run = @($tests)
            bench_run = @($benches)
            has_local_tests = [bool]($tests.Count -gt 0)
            has_local_benches = [bool]($benches.Count -gt 0)
        }
    }
    $reportOut = Join-Path $benchStage '.bin/report.test'
    $reportBuild = Invoke-Run @{ Exe = 'go'; Args = @('test', '-c', '-vet=off', '-mod=readonly', '-trimpath', '-p', '1', '-o', $reportOut, './benchmarks/report'); WorkDir = $benchRepo; TimeoutSec = 1800; Priority = $true }
    $reportLog = Join-Path $benchStage 'logs/report.build.log'
    [System.IO.File]::WriteAllText($reportLog, $reportBuild.StdOut + $reportBuild.StdErr, $benchUtf8)
    if ($reportBuild.TimedOut -or $reportBuild.ExitCode -ne 0 -or -not (Test-Path -LiteralPath $reportOut -PathType Leaf)) {
        throw "reporter test cross-compile failed; inspect $reportLog"
    }
    $benchRegistry['report'] = [ordered]@{
        package = './benchmarks/report'
        test_run = @('^Test')
        bench_run = @()
        has_local_tests = $true
        has_local_benches = $false
    }
    $reportBin = Join-Path $benchStage '.bin/report'
    $reportBinBuild = Invoke-Run @{ Exe = 'go'; Args = @('build', '-mod=readonly', '-trimpath', '-p', '1', '-o', $reportBin, './benchmarks/report'); WorkDir = $benchRepo; TimeoutSec = 1800; Priority = $true }
    if ($reportBinBuild.TimedOut -or $reportBinBuild.ExitCode -ne 0 -or -not (Test-Path -LiteralPath $reportBin -PathType Leaf)) {
        throw 'reporter cross-compile failed'
    }
    Assert-BenchRegistry $benchRegistry $benchStage

    $benchAfter = Get-BenchSource $benchPackages
    if ($benchAfter.source_snapshot_sha256 -ne $benchSource.source_snapshot_sha256) {
        throw 'source changed during compilation; stop writers and rerun'
    }
    $benchSource.go_version = $versionText
    $benchSource.created_at = (Get-Date).ToUniversalTime().ToString('o')
    $benchSource.limits = @{ GOMAXPROCS = 2; GOMEMLIMIT = '160MiB'; runs = 3; benchtime = '100ms'; nice = 19 }
    $benchSource.registry = $benchRegistry

    $benchArtifacts = [ordered]@{}
    $benchPayload = [System.Collections.Generic.SortedSet[string]]::new([System.StringComparer]::Ordinal)
    $benchPayloadPattern = '^(?:\.bin/internal-[A-Za-z0-9_-]+\.test|\.bin/report(?:\.test)?|node/nonmedia\.mjs|node/reviewed-hashes\.json|run-local-vps\.sh|local-meta\.json)$'
    foreach ($file in Get-ChildItem -LiteralPath (Join-Path $benchStage '.bin') -File) { [void]$benchPayload.Add(".bin/$($file.Name)") }
    foreach ($path in @('run-local-vps.sh', 'node/nonmedia.mjs', 'node/reviewed-hashes.json')) { [void]$benchPayload.Add($path) }
    foreach ($relative in $benchPayload) {
        if ($relative -notmatch $benchPayloadPattern) { throw "unexpected payload path: $relative" }
        $full = Join-Path $benchStage $relative
        if (-not (Test-Path -LiteralPath $full -PathType Leaf)) { throw "payload missing: $relative" }
        $benchArtifacts[$relative] = (Get-FileHash -LiteralPath $full -Algorithm SHA256).Hash.ToLowerInvariant()
    }
    $metaPath = Join-Path $benchStage 'local-meta.json'
    [System.IO.File]::WriteAllText($metaPath, ($benchSource | ConvertTo-Json -Depth 12) + "`n", $benchUtf8)
    $benchArtifacts['local-meta.json'] = (Get-FileHash -LiteralPath $metaPath -Algorithm SHA256).Hash.ToLowerInvariant()
    $payloadPath = Join-Path $benchStage 'payload-manifest.json'
    [System.IO.File]::WriteAllText($payloadPath, ($benchArtifacts | ConvertTo-Json -Depth 5) + "`n", $benchUtf8)
    $payloadHash = (Get-FileHash -LiteralPath $payloadPath -Algorithm SHA256).Hash.ToLowerInvariant()

    $benchPhase = 'prepare'
    $prepared = Invoke-Remote $benchConfig @('prepare', $benchRemoteDir) $benchRemoteSource 60
    if (-not $prepared.ok) { throw "isolated preparation failed: $($prepared.error)" }
    $benchRemotePrepared = $true
    $benchPhase = 'upload'
    foreach ($relative in $benchArtifacts.Keys) {
        Invoke-Scp $benchConfig (Join-Path $benchStage $relative) "$benchRemoteDir/$relative"
    }
    Invoke-Scp $benchConfig $payloadPath "$benchRemoteDir/payload-manifest.json"
    $benchPhase = 'native-run'
    $benchRemoteResult = Invoke-Remote $benchConfig @('run', $benchRemoteDir, $payloadHash) $benchRemoteSource 7200
    if (-not $benchRemoteResult.ok) { throw "native runner failed; remote stage $benchRemoteDir; inspect raw status/logs" }
} catch {
    $benchFailure = $_.Exception.Message
} finally {
    foreach ($name in $benchSavedEnv.Keys) {
        [Environment]::SetEnvironmentVariable($name, $benchSavedEnv[$name], 'Process')
    }
    if ($benchRemotePrepared) {
        try {
            if (-not (Test-Path -LiteralPath $benchOutputRoot -PathType Container)) {
                New-Item -ItemType Directory -Force -Path $benchOutputRoot | Out-Null
            }
            $download = Invoke-Run @{ Exe = 'scp'; Args = @(
                '-r', '-P', "$($benchConfig.sshPort)", '-i', $benchConfig.identityFile,
                '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
                '-o', 'IdentitiesOnly=yes', '-o', 'ConnectTimeout=15',
                "$($benchConfig.user)@$($benchConfig.host):$benchRemoteDir/results", $benchResults
            ); TimeoutSec = 600 }
            if ($download.TimedOut -or $download.ExitCode -ne 0) { throw 'raw download failed; evidence remains in remote stage' }
            $benchDownloaded = $true
        } catch {
            if ($benchFailure) { $benchFailure += '; ' + $_.Exception.Message } else { $benchFailure = $_.Exception.Message }
        }
    }
    # Pre-remote setup, compile or hash failures have no remote evidence; keep
    # their build logs and source manifest in the local results root.
    if (-not $benchDownloaded -and $benchStage -and (Test-Path -LiteralPath $benchStage -PathType Container)) {
        try {
            if (-not (Test-Path -LiteralPath $benchOutputRoot -PathType Container)) {
                New-Item -ItemType Directory -Force -Path $benchOutputRoot | Out-Null
            }
            New-Item -ItemType Directory -Force -Path $benchResults | Out-Null
            $localLogs = Join-Path $benchStage 'logs'
            if (Test-Path -LiteralPath $localLogs -PathType Container) {
                Copy-Item -LiteralPath $localLogs -Destination (Join-Path $benchResults 'local-logs') -Recurse -Force
            }
            foreach ($name in @('local-meta.json', 'payload-manifest.json')) {
                $source = Join-Path $benchStage $name
                if (Test-Path -LiteralPath $source -PathType Leaf) {
                    Copy-Item -LiteralPath $source -Destination (Join-Path $benchResults $name) -Force
                }
            }
            $reviewedSource = Join-Path $benchStage 'node/reviewed-hashes.json'
            if (Test-Path -LiteralPath $reviewedSource -PathType Leaf) {
                Copy-Item -LiteralPath $reviewedSource -Destination (Join-Path $benchResults 'reviewed-hashes.json') -Force
            }
        } catch {
            if ($benchFailure) { $benchFailure += '; ' + $_.Exception.Message } else { $benchFailure = $_.Exception.Message }
        }
    }
}
$benchOutcome = if ($benchFailure -like '*SSH-UNKNOWN:*') { 'unknown' } elseif ($benchFailure) { 'failed' } else { 'complete' }
$benchDriverResult = [ordered]@{
    ok = -not [bool]$benchFailure; status = $benchOutcome; stage = $benchPhase
    remote_dir = $benchRemoteDir; local_stage = $benchStage; results_dir = $benchResults
    downloaded = $benchDownloaded; remote_result = $benchRemoteResult; error = $benchFailure
}
if ($benchStage -and (Test-Path -LiteralPath $benchStage -PathType Container)) {
    [System.IO.File]::WriteAllText((Join-Path $benchStage 'driver-result.json'), ($benchDriverResult | ConvertTo-Json -Depth 8) + "`n", $benchUtf8)
}
if (Test-Path -LiteralPath $benchResults -PathType Container) {
    [System.IO.File]::WriteAllText((Join-Path $benchResults 'driver-result.json'), ($benchDriverResult | ConvertTo-Json -Depth 8) + "`n", $benchUtf8)
}
$benchDriverResult | ConvertTo-Json -Depth 8
if ($benchOutcome -eq 'unknown') { Write-Host 'SSH outcome UNKNOWN: inspect remote run-status.json/runner.log; do not replay the runner.' }
Write-Host 'Staging retained. No production service, DB, config or session operations were requested.'
if ($benchFailure) { exit 1 }
exit 0
