<#
  Offline PowerShell self-checks for deploy/update.ps1.
  Run: pwsh -NoProfile -File deploy/test_update.ps1
  No network, Go toolchain, SSH, or real config is used; the command runner is a fake.
#>
param()

$ErrorActionPreference = 'Stop'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
. (Join-Path $here 'update.ps1') -Library

$script:Pass = 0
$script:Fail = 0

function Assert-True {
    param([string]$Name, [bool]$Condition)
    if ($Condition) { $script:Pass++; Write-Host "PASS $Name" }
    else { $script:Fail++; Write-Host "FAIL $Name" -ForegroundColor Red }
}

$baseTemp = Join-Path ([System.IO.Path]::GetTempPath()) 'opencode'
if (-not (Test-Path -LiteralPath $baseTemp -PathType Container)) { $baseTemp = [System.IO.Path]::GetTempPath() }
$temp = Join-Path $baseTemp ('rhinzero-update-test-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $temp | Out-Null
$identity = Join-Path $temp 'id_test'
Set-Content -LiteralPath $identity -Value 'SENTINEL-NOT-A-KEY' -NoNewline

function New-Config {
    return @{
        host = 'vps.example.com'; user = 'root'; identityFile = $identity
        remoteDir = '/opt/rhinzero-go'; service = 'rhinzero-go'; nodeService = 'rhinzero-pm2'
        readyUrl = 'http://127.0.0.1:8080/readyz'; sshPort = 22
    }
}

function Write-Config([string]$Path, [hashtable]$Config) {
    $Config | ConvertTo-Json | Set-Content -LiteralPath $Path -Encoding utf8
}

function Assert-ConfigRejected {
    param([string]$Name, [hashtable]$Config)
    $path = Join-Path $temp ('bad-' + [guid]::NewGuid().ToString('N') + '.json')
    Write-Config $path $Config
    $threw = $false
    try { Read-Config -Path $path | Out-Null } catch { $threw = $true }
    Assert-True -Name $Name -Condition $threw
}

# --- quoting and remote argv ----------------------------------------------
Assert-True 'single quote is shell-quoted' ((ConvertTo-ShQuote "a'b") -eq "'a'\''b'")
$command = New-RemoteCommand @('hash', '--path', '/opt/x')
Assert-True 'remote command is one quoted python3 argv' ($command -eq "python3 - 'hash' '--path' '/opt/x'")
$injection = New-RemoteCommand @('hash', '--path', '/tmp/$(reboot); x')
Assert-True 'metacharacters stay inside single quotes' ($injection.Contains("'/tmp/`$(reboot); x'"))

# --- config validation -----------------------------------------------------
$configPath = Join-Path $temp 'update.local.json'
Write-Config $configPath (New-Config)
$loaded = Read-Config -Path $configPath
Assert-True 'valid config accepted' ($loaded.service -eq 'rhinzero-go')

$bad = New-Config; $bad.readyUrl = 'http://example.com/readyz'
Assert-ConfigRejected 'non-localhost readyUrl rejected' $bad
$bad = New-Config; $bad.readyUrl = 'http://localhost/readyz?x=1'
Assert-ConfigRejected 'readyUrl query rejected' $bad
$bad = New-Config; $bad.readyUrl = 'http://user:pass@localhost/readyz'
Assert-ConfigRejected 'readyUrl credentials rejected' $bad
$bad = New-Config; $bad.remoteDir = '/opt/rhinzero-go; reboot'
Assert-ConfigRejected 'remoteDir injection rejected' $bad
$bad = New-Config; $bad.service = 'rhinzero-go;reboot'
Assert-ConfigRejected 'service injection rejected' $bad
$bad = New-Config; $bad['extra'] = 'x'
Assert-ConfigRejected 'unknown config key rejected' $bad

# --- fake runner -----------------------------------------------------------
$script:Repo = $temp
$script:Head = 'abcdef1234567890abcdef1234567890abcdef12'
$script:Origin = $script:Head
$script:Log = [System.Collections.Generic.List[string]]::new()
$script:Remote = [System.Collections.Generic.List[string]]::new()
$script:Uploaded = $null
$script:BadHash = $false
$script:Status = ''
$script:SshExit = 0

$script:Runner = {
    param($Spec)
    $exe = [string]$Spec.Exe
    $script:Log.Add($exe)
    if ($exe -eq 'git') {
        $joined = ($Spec.Args -join ' ')
        if ($joined -match 'rev-parse --show-toplevel') { $out = $script:Repo }
        elseif ($joined -match 'rev-parse --verify origin/main') { $out = $script:Origin }
        elseif ($joined -match 'rev-parse HEAD') { $out = $script:Head }
        elseif ($joined -match 'status') { $out = $script:Status }
        else { $out = '' }
        return @{ ExitCode = 0; StdOut = $out; StdErr = ''; TimedOut = $false }
    }
    if ($exe -eq 'go') {
        $index = [array]::IndexOf($Spec.Args, '-o')
        $outFile = $Spec.Args[$index + 1]
        New-Item -ItemType Directory -Force -Path (Split-Path -Parent $outFile) | Out-Null
        [System.IO.File]::WriteAllBytes($outFile, [System.Text.Encoding]::UTF8.GetBytes('fake-binary'))
        return @{ ExitCode = 0; StdOut = ''; StdErr = ''; TimedOut = $false }
    }
    if ($exe -eq 'scp') {
        $script:Uploaded = $Spec.Args[-2]
        return @{ ExitCode = 0; StdOut = ''; StdErr = ''; TimedOut = $false }
    }
    if ($exe -eq 'ssh') {
        $command = [string]$Spec.Args[-1]
        $script:Remote.Add($command)
        if ($command -match "'inspect'") { $out = '{"ok":true,"errors":[]}' }
        elseif ($command -match "'prepare'") { $out = '{"ok":true}' }
        elseif ($command -match "'hash'") {
            if ($script:BadHash) { $hash = 'deadbeef' }
            else { $hash = (Get-FileHash -LiteralPath $script:Uploaded -Algorithm SHA256).Hash.ToLowerInvariant() }
            $out = '{"ok":true,"sha256":"' + $hash + '"}'
        }
        elseif ($command -match "'apply'") { $out = '{"ok":true,"stage":"done"}' }
        else { $out = '{"ok":false,"error":"unexpected"}' }
        return @{ ExitCode = $script:SshExit; StdOut = $out; StdErr = ''; TimedOut = $false }
    }
    return @{ ExitCode = 0; StdOut = ''; StdErr = ''; TimedOut = $false }
}

# --- switch conflict and status parsing -----------------------------------
$script:Status = ''
$script:Origin = '0000000000000000000000000000000000000000'
$rc = Invoke-Update -ConfigPath $configPath -DryRun
Assert-True 'HEAD != origin/main rejected' ($rc -eq 1)
$script:Origin = $script:Head

$rc = Invoke-Update -ConfigPath $configPath -DryRun -Apply
Assert-True 'dryrun+apply rejected' ($rc -eq 1)

$script:Status = " M cmd/rhinzero/main.go`0"
$rc = Invoke-Update -ConfigPath $configPath -DryRun
Assert-True 'first dirty tracked line rejected' ($rc -eq 1)

$script:Status = " M update.local.json`0"
$rc = Invoke-Update -ConfigPath $configPath -DryRun
Assert-True 'tracked config change rejected' ($rc -eq 1)

$script:Status = "?? update.local.json`0?? dist/rhinzero-linux-amd64`0"
$rc = Invoke-Update -ConfigPath $configPath -DryRun
Assert-True 'untracked config and dist allowed' ($rc -eq 0)
$script:Status = ''

$script:SshExit = 1
$script:Uploaded = $identity
$threw = $false
try { Invoke-Remote $loaded @('hash', '--path', '/x') 'source' 10 | Out-Null } catch { $threw = $true }
Assert-True 'nonzero exit with ok JSON rejected' $threw
$script:SshExit = 0

# --- dry run: no build/ssh/scp --------------------------------------------
$script:Log.Clear(); $script:Remote.Clear()
$rc = Invoke-Update -ConfigPath $configPath -DryRun
Assert-True 'dry run exits 0' ($rc -eq 0)
Assert-True 'dry run runs no build or network command' (@($script:Log | Where-Object { $_ -in @('go', 'ssh', 'scp') }).Count -eq 0)

# --- default upload: no apply/stop ----------------------------------------
$script:Log.Clear(); $script:Remote.Clear(); $script:BadHash = $false
$rc = Invoke-Update -ConfigPath $configPath
Assert-True 'default upload exits 0' ($rc -eq 0)
Assert-True 'default upload hashes the staged file' (@($script:Remote | Where-Object { $_ -match "'hash'" }).Count -ge 1)
Assert-True 'default upload never applies' (@($script:Remote | Where-Object { $_ -match "'apply'" }).Count -eq 0)

# --- upload hash mismatch blocks apply ------------------------------------
$script:Log.Clear(); $script:Remote.Clear(); $script:BadHash = $true
$rc = Invoke-Update -ConfigPath $configPath -Apply
Assert-True 'hash mismatch fails' ($rc -eq 1)
Assert-True 'hash mismatch never calls apply' (@($script:Remote | Where-Object { $_ -match "'apply'" }).Count -eq 0)

$script:Runner = $null
Remove-Item -LiteralPath $temp -Recurse -Force

Write-Host ''
Write-Host ("{0} passed, {1} failed" -f $script:Pass, $script:Fail)
if ($script:Fail -gt 0) { exit 1 }
exit 0
