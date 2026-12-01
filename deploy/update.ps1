<#
.SYNOPSIS
  Build the Rhinzero-Go Linux binary and upload it, optionally applying it live.

.DESCRIPTION
  Default: validate the local config/git state, build from the exact HEAD that
  matches the local origin/main, upload the binary to a unique private
  .updates path, and verify its remote SHA-256. The service is not stopped.

  -DryRun: print the plan only; local git/path checks, no build, no SSH.

  -Apply: after the verified upload, run the single remote Python engine that
  stops the service, backs it up, swaps the binary, edits only
  WA_PROCESS_AFTER_MS, starts the service once, and verifies readiness, hashes,
  NRestarts and SQLite quick_check. No rollback, no DB restore, no Node start.

  Requirements: PowerShell 7, local go/git/scp/ssh, python3 on the remote host,
  root SSH user, strict known_hosts prepared beforehand.

.PARAMETER ConfigPath
  Local JSON config. Defaults to update.local.json next to this script (gitignored).

.PARAMETER DryRun
  Print the plan only.

.PARAMETER Apply
  Enable the live stopped-service update after the verified upload.

.PARAMETER Library
  Load functions only for tests.
#>
param(
    [string]$ConfigPath = (Join-Path $PSScriptRoot 'update.local.json'),
    [switch]$DryRun,
    [switch]$Apply,
    [switch]$Library
)

$script:Root = $PSScriptRoot
$script:Repo = Split-Path -Parent $PSScriptRoot
$script:Runner = $null
$script:Stage = 'init'
$script:Staged = $null
$script:Backup = $null

function Invoke-Real {
    param([hashtable]$Spec)
    $psi = [System.Diagnostics.ProcessStartInfo]::new()
    $psi.FileName = [string]$Spec.Exe
    foreach ($arg in @($Spec.Args)) { [void]$psi.ArgumentList.Add([string]$arg) }
    if ($Spec.WorkDir) { $psi.WorkingDirectory = [string]$Spec.WorkDir }
    $psi.UseShellExecute = $false
    $psi.CreateNoWindow = $true
    $psi.RedirectStandardOutput = $true
    $psi.RedirectStandardError = $true
    $hasInput = $null -ne $Spec.Stdin
    $psi.RedirectStandardInput = $hasInput
    if ($hasInput) { $psi.StandardInputEncoding = [System.Text.UTF8Encoding]::new($false) }
    $psi.StandardOutputEncoding = [System.Text.UTF8Encoding]::new($false)
    $psi.StandardErrorEncoding = [System.Text.UTF8Encoding]::new($false)

    $proc = [System.Diagnostics.Process]::new()
    $proc.StartInfo = $psi
    [void]$proc.Start()
    if ($Spec.Priority) {
        try { $proc.PriorityClass = [System.Diagnostics.ProcessPriorityClass]::BelowNormal } catch { }
    }
    $stdout = $proc.StandardOutput.ReadToEndAsync()
    $stderr = $proc.StandardError.ReadToEndAsync()
    if ($hasInput) {
        $proc.StandardInput.Write([string]$Spec.Stdin)
        $proc.StandardInput.Close()
    }
    $timeoutMs = if ($Spec.TimeoutSec) { [int]$Spec.TimeoutSec * 1000 } else { 120000 }
    if (-not $proc.WaitForExit($timeoutMs)) {
        try { $proc.Kill($true) } catch { }
        return @{ ExitCode = -1; StdOut = ''; StdErr = ''; TimedOut = $true }
    }
    $proc.WaitForExit()
    return @{ ExitCode = $proc.ExitCode; StdOut = $stdout.Result; StdErr = $stderr.Result; TimedOut = $false }
}

function Invoke-Run {
    param([hashtable]$Spec)
    if ($null -ne $script:Runner) { return (& $script:Runner $Spec) }
    return Invoke-Real -Spec $Spec
}

function ConvertTo-ShQuote {
    param([string]$Value)
    return "'" + $Value.Replace("'", "'\''") + "'"
}

function New-RemoteCommand {
    param([string[]]$Arguments)
    $quoted = $Arguments | ForEach-Object { ConvertTo-ShQuote ([string]$_) }
    return 'python3 - ' + ($quoted -join ' ')
}

function Read-Config {
    param([string]$Path)
    if (-not (Test-Path -LiteralPath $Path -PathType Leaf)) { throw "config not found: $Path" }
    try { $raw = Get-Content -LiteralPath $Path -Raw | ConvertFrom-Json -AsHashtable }
    catch { throw 'config is not valid JSON' }
    if ($raw -isnot [hashtable]) { throw 'config must be a JSON object' }

    $allowed = @('host', 'user', 'identityFile', 'remoteDir', 'service', 'nodeService', 'readyUrl', 'sshPort')
    foreach ($key in $raw.Keys) {
        if ($allowed -notcontains [string]$key) { throw "unknown config key: $key" }
    }
    $cfg = @{}
    $cfg.host = [string]$raw['host']
    if ($cfg.host -notmatch '^[A-Za-z0-9][A-Za-z0-9.-]*$') { throw 'invalid host' }
    $cfg.user = [string]$raw['user']
    if ($cfg.user -notmatch '^[A-Za-z0-9_][A-Za-z0-9_.-]*$') { throw 'invalid user' }
    $cfg.remoteDir = [string]$raw['remoteDir']
    if ($cfg.remoteDir -notmatch '^/[A-Za-z0-9._/-]+$' -or $cfg.remoteDir -eq '/' -or
        $cfg.remoteDir.EndsWith('/') -or $cfg.remoteDir.Contains('..') -or $cfg.remoteDir.Contains('//')) {
        throw 'invalid remoteDir'
    }
    foreach ($name in @('service', 'nodeService')) {
        $cfg[$name] = [string]$raw[$name]
        if ($cfg[$name] -notmatch '^[A-Za-z0-9][A-Za-z0-9_.@-]*$') { throw "invalid $name" }
    }

    $url = [string]$raw['readyUrl']
    [System.Uri]$uri = $null
    if (-not [System.Uri]::TryCreate($url, [System.UriKind]::Absolute, [ref]$uri) -or
        $uri.Scheme -ne 'http' -or $uri.UserInfo -or $uri.Query -or $uri.Fragment) {
        throw 'readyUrl must be plain http without credentials, query, or fragment'
    }
    if ($uri.Host -notin @('127.0.0.1', 'localhost', '[::1]', '::1')) {
        throw 'readyUrl host must be localhost or 127.0.0.1'
    }
    $cfg.readyUrl = $url

    $port = 22
    if ($raw.ContainsKey('sshPort')) {
        $parsed = 0
        if (-not [int]::TryParse([string]$raw['sshPort'], [ref]$parsed) -or $parsed -lt 1 -or $parsed -gt 65535) {
            throw 'invalid sshPort'
        }
        $port = $parsed
    }
    $cfg.sshPort = $port

    $identity = [string]$raw['identityFile']
    if ([string]::IsNullOrWhiteSpace($identity)) { throw 'identityFile is required' }
    if ($identity.StartsWith('~')) {
        $identity = Join-Path $HOME $identity.Substring(1).TrimStart('\', '/')
    }
    if (-not [System.IO.Path]::IsPathRooted($identity)) { $identity = Join-Path (Split-Path -Parent $Path) $identity }
    try { $identity = (Resolve-Path -LiteralPath $identity -ErrorAction Stop).ProviderPath }
    catch { throw 'identityFile not found' }
    if (-not (Test-Path -LiteralPath $identity -PathType Leaf)) { throw 'identityFile is not a file' }
    $cfg.identityFile = $identity
    return $cfg
}

function Get-Git {
    param([string[]]$Arguments, [switch]$AllowFail, [switch]$Raw)
    $r = Invoke-Run @{ Exe = 'git'; Args = (@('-C', $script:Repo) + $Arguments); TimeoutSec = 60 }
    if ($r.ExitCode -ne 0) {
        if ($AllowFail) { return $null }
        throw 'git command failed'
    }
    if ($Raw) { return $r.StdOut }
    return $r.StdOut.Trim()
}

function Get-RelPath {
    param([string]$Path)
    $root = [System.IO.Path]::GetFullPath($script:Repo).TrimEnd('\', '/')
    $full = [System.IO.Path]::GetFullPath($Path)
    $prefix = $root + [System.IO.Path]::DirectorySeparatorChar
    if ($full.StartsWith($prefix, [System.StringComparison]::OrdinalIgnoreCase)) {
        return $full.Substring($prefix.Length).Replace('\', '/')
    }
    return $null
}

function Get-Plan {
    param($Config, [string]$Commit)
    return @(
        'DRY RUN - no build, no upload, no remote change',
        "target: $($Config.user)@$($Config.host):$($Config.remoteDir)",
        "service: $($Config.service); node service: $($Config.nodeService)",
        "commit: $Commit",
        '1. build linux/amd64 (CGO=0, -trimpath, -p 1, GOMAXPROCS=2) from HEAD == origin/main',
        "2. upload only the binary to $($Config.remoteDir)/.updates/rhinzero-<commit>-<stamp>.bin and verify SHA-256",
        '3. default stops here; -Apply stops the service, backs up state, swaps the binary, sets WA_PROCESS_AFTER_MS, starts once and verifies',
        '4. no rollback, no DB restore, no Node start'
    ) -join "`n"
}

function Invoke-Remote {
    param($Config, [string[]]$Arguments, [string]$Source, [int]$TimeoutSec = 120)
    $sshArgs = @(
        '-p', "$($Config.sshPort)", '-i', $Config.identityFile,
        '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
        '-o', 'IdentitiesOnly=yes', '-o', 'ConnectTimeout=15',
        "$($Config.user)@$($Config.host)", (New-RemoteCommand $Arguments)
    )
    $r = Invoke-Run @{ Exe = 'ssh'; Args = $sshArgs; Stdin = $Source; TimeoutSec = $TimeoutSec }
    if ($r.TimedOut) { throw 'SSH-UNKNOWN: remote command timed out' }
    if ($r.ExitCode -eq 255) { throw 'SSH-UNKNOWN: ssh transport failed' }
    $result = $null
    foreach ($line in ($r.StdOut -split "`n")) {
        if (-not $line.TrimStart().StartsWith('{')) { continue }
        try { $result = $line | ConvertFrom-Json -AsHashtable } catch { }
    }
    if ($null -eq $result) { throw "remote engine failed (exit $($r.ExitCode)) without a structured result" }
    if ($r.ExitCode -ne 0 -and $result.ok) {
        throw "remote engine reported success with nonzero exit ($($r.ExitCode))"
    }
    return $result
}

function Invoke-Build {
    param([string]$OutFile, [string]$Commit, [string]$Version)
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $OutFile) | Out-Null
    $date = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ss') + 'Z'
    $ldflags = "-s -w -X github.com/imlangley/rhinzero-go/internal/buildinfo.Version=$Version -X github.com/imlangley/rhinzero-go/internal/buildinfo.Commit=$Commit -X github.com/imlangley/rhinzero-go/internal/buildinfo.Date=$date"
    $saved = @{}
    foreach ($name in @('GOOS', 'GOARCH', 'CGO_ENABLED', 'GOMAXPROCS')) {
        $saved[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
    }
    $r = $null
    try {
        [Environment]::SetEnvironmentVariable('GOOS', 'linux', 'Process')
        [Environment]::SetEnvironmentVariable('GOARCH', 'amd64', 'Process')
        [Environment]::SetEnvironmentVariable('CGO_ENABLED', '0', 'Process')
        [Environment]::SetEnvironmentVariable('GOMAXPROCS', '2', 'Process')
        $r = Invoke-Run @{
            Exe = 'go'
            Args = @('build', '-trimpath', '-p', '1', '-ldflags', $ldflags, '-o', $OutFile, './cmd/rhinzero')
            WorkDir = $script:Repo
            TimeoutSec = 1800
            Priority = $true
        }
    } finally {
        foreach ($name in $saved.Keys) {
            [Environment]::SetEnvironmentVariable($name, $saved[$name], 'Process')
        }
    }
    if ($null -eq $r -or $r.TimedOut -or $r.ExitCode -ne 0 -or -not (Test-Path -LiteralPath $OutFile -PathType Leaf)) {
        throw 'go build failed'
    }
    return (Get-FileHash -LiteralPath $OutFile -Algorithm SHA256).Hash.ToLowerInvariant()
}

function Invoke-Scp {
    param($Config, [string]$LocalPath, [string]$RemotePath)
    $argsList = @(
        '-P', "$($Config.sshPort)", '-i', $Config.identityFile,
        '-o', 'BatchMode=yes', '-o', 'StrictHostKeyChecking=yes',
        '-o', 'IdentitiesOnly=yes', '-o', 'ConnectTimeout=15',
        $LocalPath, "$($Config.user)@$($Config.host):$RemotePath"
    )
    $r = Invoke-Run @{ Exe = 'scp'; Args = $argsList; TimeoutSec = 600 }
    if ($r.TimedOut) { throw 'SSH-UNKNOWN: scp timed out' }
    if ($r.ExitCode -eq 255) { throw 'SSH-UNKNOWN: scp transport failed' }
    if ($r.ExitCode -ne 0) { throw 'scp failed' }
}

function Invoke-Update {
    param([string]$ConfigPath, [switch]$DryRun, [switch]$Apply)
    if ($DryRun -and $Apply) {
        Write-Host 'ERROR: -DryRun and -Apply are mutually exclusive.'
        return 1
    }
    $script:Stage = 'init'
    $script:Staged = $null
    $script:Backup = $null
    $script:ApplyStarted = $false
    $unknown = $false
    try {
        $resolved = if ([System.IO.Path]::IsPathRooted($ConfigPath)) { $ConfigPath } else { Join-Path $script:Root $ConfigPath }
        $config = Read-Config -Path $resolved

        $head = Get-Git @('rev-parse', 'HEAD')
        $origin = Get-Git @('rev-parse', '--verify', 'origin/main') -AllowFail
        if (-not $head -or -not $origin -or $head -ne $origin) { throw 'HEAD must equal local origin/main (fetch/merge manually first)' }
        $status = Get-Git @('status', '--porcelain=v1', '-z', '--untracked-files=all') -Raw
        $configRel = Get-RelPath $resolved
        foreach ($record in ($status -split "`0")) {
            if ([string]::IsNullOrEmpty($record)) { continue }
            if ($record.Length -lt 4) { throw 'dirty worktree entry: unreadable status record' }
            $flags = $record.Substring(0, 2)
            $path = $record.Substring(3).Replace('\', '/')
            $untrackedAllowed = ($flags -eq '??') -and (
                ($configRel -and $path -eq $configRel) -or
                $path -eq 'dist' -or $path.StartsWith('dist/')
            )
            if (-not $untrackedAllowed) { throw "dirty worktree entry: $path" }
        }

        $commit = $head.Substring(0, 12)
        if ($DryRun) {
            Write-Host (Get-Plan -Config $config -Commit $commit)
            return 0
        }

        $script:Stage = 'build'
        $outFile = Join-Path $script:Repo 'dist/rhinzero-linux-amd64'
        $hash = Invoke-Build -OutFile $outFile -Commit $commit -Version $commit

        $script:Stage = 'prepare'
        $source = [System.IO.File]::ReadAllText((Join-Path $script:Root 'update_remote.py'), [System.Text.UTF8Encoding]::new($false)).Replace("`r`n", "`n")
        if (-not $source.EndsWith("`n")) { $source += "`n" }
        $prepared = Invoke-Remote $config @('prepare', '--dir', $config.remoteDir) $source 60
        if (-not $prepared.ok) { throw 'prepare failed' }

        $stamp = (Get-Date).ToUniversalTime().ToString('yyyyMMddTHHmmssZ') + '-' + [guid]::NewGuid().ToString('N').Substring(0, 8)
        $staged = "$($config.remoteDir)/.updates/rhinzero-$commit-$stamp.bin"
        $script:Staged = $staged
        $script:Stage = 'upload'
        Invoke-Scp $config $outFile $staged

        $script:Stage = 'hash'
        $remoteHash = Invoke-Remote $config @('hash', '--path', $staged) $source 60
        if (-not $remoteHash.ok -or $remoteHash.sha256 -ne $hash) {
            throw 'uploaded binary hash mismatch; apply not started'
        }

        if (-not $Apply) {
            Write-Host "Uploaded: $staged"
            Write-Host "SHA-256: $hash"
            Write-Host 'Not applied (pass -Apply for the live update).'
            return 0
        }

        $script:Stage = 'apply'
        $script:ApplyStarted = $true
        $backup = "$($config.remoteDir)/.backups/update-$stamp"
        $script:Backup = $backup
        $result = Invoke-Remote $config @(
            'apply', '--dir', $config.remoteDir, '--service', $config.service,
            '--node-service', $config.nodeService, '--staged', $staged,
            '--expected-sha', $hash, '--commit', $commit, '--version', $commit,
            '--ready-url', $config.readyUrl, '--backup-dir', $backup
        ) $source 900

        if (-not $result.ok) {
            Write-Host "APPLY FAILED at stage $($result.stage): $($result.error)"
            Write-Host "service: stopped=$($result.stopped) stop_attempted=$($result.stop_attempted) started=$($result.started) start_attempted=$($result.start_attempted) verified=$($result.verified)"
            if ($result.backup) { Write-Host "backup: $($result.backup)" }
            if ($result.started) { Write-Host 'state: started but not verified; inspect the service; no automatic rollback.' }
            elseif ($result.start_attempted) { Write-Host 'state: start was attempted; service state not verified; inspect before any further action.' }
            elseif ($result.stop_attempted -and -not $result.stopped) { Write-Host 'state: stop was attempted; service state not verified; inspect before any further action.' }
            elseif ($result.stopped) { Write-Host 'state: stopped by this run; no automatic rollback or Node start.' }
            else { Write-Host 'state: untouched by this run.' }
            return 1
        }

        Write-Host '=== update report ==='
        Write-Host "commit: $commit"
        Write-Host "installed sha256: $($result.installed_sha256)"
        Write-Host "backup: $($result.backup) (sha256 $($result.backup_sha256), $($result.backup_entries) entries)"
        Write-Host "WA_PROCESS_AFTER_MS: $($result.cutoff_ms) (effective process value verified)"
        Write-Host "service: active; started once; NRestarts stable"
        Write-Host "readiness: ready=true commit=$commit version=$commit"
        Write-Host 'sqlite quick_check: ok (app-data + whatsmeow, mode=ro)'
        if ($result.unverified) { Write-Host "unverified: $($result.unverified -join '; ')" }
        Write-Host 'unverified: WhatsApp session/device behavior and media rendering; check manually.'
        return 0
    } catch {
        $message = $_.Exception.Message
        if ($message -like 'SSH-UNKNOWN:*') { $unknown = $true }
        Write-Host "UPDATE FAILED at stage $($script:Stage): $message"
        if ($unknown) { Write-Host 'remote outcome: UNKNOWN; do not retry; service state is not verified.' }
        elseif ($script:ApplyStarted) { Write-Host 'state: apply was invoked; partial changes are possible; inspect before any further action.' }
        else { Write-Host 'state: service untouched by this run.' }
        if ($script:Staged) { Write-Host "staged: $($script:Staged)" }
        if ($script:Backup) { Write-Host "backup: $($script:Backup)" }
        Write-Host 'No automatic rollback, DB restore, or Node start.'
        return 1
    }
}

if (-not $Library) {
    exit (Invoke-Update -ConfigPath $ConfigPath -DryRun:$DryRun -Apply:$Apply)
}
