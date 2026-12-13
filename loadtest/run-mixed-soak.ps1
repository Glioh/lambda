param(
    [string]$Duration = '30m',
    [string]$ControlDuration = '2m',
    [string]$RestartInterval = '2m',
    [string]$OutDir
)
$ErrorActionPreference = 'Stop'
$repoRoot = Split-Path -Parent $PSScriptRoot
if (!$OutDir) { $OutDir = Join-Path $repoRoot 'docs/research/raw/ah8-mixed-soak' }
$OutDir = [IO.Path]::GetFullPath($OutDir)
if (Test-Path (Join-Path $OutDir 'operations.jsonl')) { throw 'Use a fresh output directory to avoid mixing evidence.' }
New-Item -ItemType Directory -Path $OutDir -Force | Out-Null
$env:TEST_DATABASE_URL = 'postgres://lambda:lambda@localhost:55433/lambda?sslmode=disable'
$env:TEST_TEMPORAL_ADDRESS = 'localhost:57233'
$env:TEST_TEMPORAL_NAMESPACE = 'lambda-test'
$env:MIXED_SOAK = '1'
$env:MIXED_SOAK_DURATION = $Duration
$env:MIXED_CONTROL_DURATION = $ControlDuration
$env:MIXED_RESTART_INTERVAL = $RestartInterval
$env:DURABLE_BENCH_OUT = $OutDir
$machine = [ordered]@{
    recorded_at = [DateTime]::UtcNow.ToString('o')
    source = (& git -C $repoRoot rev-parse HEAD)
    status = @(& git -C $repoRoot status --short)
    os = (Get-CimInstance Win32_OperatingSystem | Select-Object Caption, Version, TotalVisibleMemorySize)
    cpu = @(Get-CimInstance Win32_Processor | Select-Object Name, NumberOfCores, NumberOfLogicalProcessors)
    go = (& go version)
    node = (& node --version)
    docker = (& docker info --format '{{json .ServerVersion}} {{json .NCPU}} {{json .MemTotal}} {{json .OperatingSystem}}')
    containers = @(& docker ps --format '{{json .}}' | ForEach-Object { $_ | ConvertFrom-Json | Select-Object Names, Image, ID, State, Status })
    hashes = @(Get-FileHash -Algorithm SHA256 -LiteralPath (Join-Path $repoRoot 'apps/api/internal/durable/bench_mixed_test.go'), (Join-Path $repoRoot 'apps/api/internal/durable/bench_mixed_worker_test.go') | Select-Object Hash, Path)
}
$machine | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath (Join-Path $OutDir 'machine.json')
$binary = Join-Path $env:TEMP ('ah8-mixed-' + [guid]::NewGuid().ToString('N') + '.test.exe')
Push-Location (Join-Path $repoRoot 'apps/api')
try {
    & go test -c -o $binary ./internal/durable
    if ($LASTEXITCODE -ne 0) { throw 'Go benchmark compilation failed.' }
    $run = Start-Process -FilePath $binary -ArgumentList '-test.run=^TestMixedSoak$', '-test.count=1', '-test.v', '-test.timeout=45m' -WindowStyle Hidden -PassThru -RedirectStandardOutput (Join-Path $OutDir 'measurements.log') -RedirectStandardError (Join-Path $OutDir 'stderr.log')
    while (!$run.HasExited) {
        $processRows = @(Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $binary } | Select-Object Id, CPU, WorkingSet64, PrivateMemorySize64, Threads)
        # Copy only thread counts, never expand process/thread handles into the evidence.
        $processRows = @($processRows | ForEach-Object { [ordered]@{pid=$_.Id; cpu_seconds=$_.CPU; working_set_bytes=$_.WorkingSet64; private_bytes=$_.PrivateMemorySize64; threads=$_.Threads.Count} })
        $stats = @(& docker stats --no-stream --format '{{json .}}' lambda-api-postgres-1 lambda-api-temporal-1)
        [ordered]@{at=[DateTime]::UtcNow.ToString('o'); processes=$processRows; containers=$stats} | ConvertTo-Json -Depth 5 -Compress | Add-Content -LiteralPath (Join-Path $OutDir 'host-resources.jsonl')
        Start-Sleep -Seconds 30
        $run.Refresh()
    }
    $run.WaitForExit()
    $exitCode = $run.ExitCode
    [ordered]@{at=[DateTime]::UtcNow.ToString('o'); exit_code=$exitCode} | ConvertTo-Json | Set-Content -LiteralPath (Join-Path $OutDir 'exit.json')
    if ($exitCode -ne 0) { throw "Mixed soak failed (exit $exitCode); inspect the raw logs." }
} finally {
    # A unique binary path identifies only this run's parent and worker subprocesses.
    Get-Process -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $binary } | Stop-Process -ErrorAction SilentlyContinue
    Pop-Location
    if (Test-Path -LiteralPath $binary) { Remove-Item -LiteralPath $binary }
}
& node --import tsx (Join-Path $PSScriptRoot 'src/analyze-mixed-soak.ts') $OutDir
if ($LASTEXITCODE -ne 0) { throw 'Mixed-soak evidence gates failed; inspect analysis.json.' }
