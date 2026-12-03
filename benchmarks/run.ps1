# Benchmark driver — Windows host (local i5 or any dev box).
# Generates the synthetic fixture set, runs the Go media matrix, then the real
# v1 Node pipeline on the same fixtures. Results are JSONL + summary.md.
param(
    [string]$Label = $env:COMPUTERNAME,
    [int]$Runs = 3,
    [switch]$SkipNode,
    [switch]$SkipGo,
    [switch]$ForceFixtures
)

$ErrorActionPreference = 'Stop'
$root = Resolve-Path (Join-Path $PSScriptRoot '..')
Push-Location $root
try {
    $env:GOMAXPROCS = '2'
    $bin = Join-Path $PSScriptRoot '.bin'
    New-Item -ItemType Directory -Force -Path $bin | Out-Null

    $stamp = (Get-Date).ToUniversalTime().ToString('yyyyMMddTHHmmssZ')
    $results = Join-Path $PSScriptRoot "results/$Label-$stamp"
    New-Item -ItemType Directory -Force -Path $results | Out-Null
    $fixtures = Join-Path $PSScriptRoot 'fixtures'

    Write-Host "== fixtures =="
    go build -o (Join-Path $bin 'genfixtures.exe') ./benchmarks/genfixtures
    $genArgs = @('-out', $fixtures)
    if ($ForceFixtures) { $genArgs += '-force' }
    & (Join-Path $bin 'genfixtures.exe') @genArgs

    $env:BENCH_MATRIX = '1'
    $env:BENCH_FIXTURES = $fixtures
    $env:BENCH_OUT = $results
    $env:BENCH_RUNS = "$Runs"

    if (-not $SkipGo) {
        Write-Host "== go media matrix =="
        go test -timeout 60m ./internal/media/ffmpeg -run '^TestBenchMatrix$' -count=1 -v 2>&1 |
            Tee-Object -FilePath (Join-Path $results 'go-media.log') | Select-Object -Last 20
        Write-Host "== go sound/qc matrix =="
        go test -timeout 60m ./internal/commands -run '^TestBench(Sound|QC)Matrix$' -count=1 -v 2>&1 |
            Tee-Object -FilePath (Join-Path $results 'go-commands.log') | Select-Object -Last 20
    }

    if (-not $SkipNode) {
        $v1 = Resolve-Path (Join-Path $root '../rhinzero')
        Write-Host "== node v1 pipeline =="
        node (Join-Path $PSScriptRoot 'node/run.mjs') --fixtures $fixtures --out $results --v1 $v1 --runs $Runs 2>&1 |
            Tee-Object -FilePath (Join-Path $results 'node.log') | Select-Object -Last 20
    }

    Write-Host "== report =="
    go run ./benchmarks/report -dir $results

    Write-Host "results: $results"
    Write-Host "summary: $(Join-Path $results 'summary.md')"
}
finally {
    Pop-Location
}
