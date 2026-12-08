# Windows local stack. Keep this operator terminal open independently of chat.
param(
    [string]$Archive = (Join-Path $env:TEMP 'cifar-10-binary.tar.gz'),
    [int]$ApiPort = 8080,
    [int]$InboxPort = 8081
)
$ErrorActionPreference = 'Stop'
Push-Location (Join-Path $PSScriptRoot '..')
$children = @()
try {
    if (!$env:WORLDSWEEP_DB_PASSWORD) { throw 'Set WORLDSWEEP_DB_PASSWORD to the password for your local Postgres volume.' }
    foreach ($port in @($ApiPort, $InboxPort)) {
        $probe = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, $port)
        try { $probe.Start() } finally { $probe.Stop() }
    }
    if ($ApiPort -eq $InboxPort) { throw 'Choose separate API and inbox ports.' }
    $runtime = New-Item -ItemType Directory -Force '.worldsweep'
    $workload = 'workloads/cifar10-smoke'
    if (!(Test-Path "$workload/train.bin") -or !(Test-Path "$workload/validation.bin")) {
        if (!(Test-Path $Archive)) {
            $partial = "$Archive.$PID.download"
            try {
                curl.exe -fL 'https://www.cs.toronto.edu/~kriz/cifar-10-binary.tar.gz' -o $partial
                if ($LASTEXITCODE) { throw 'CIFAR-10 download failed' }
                Move-Item $partial $Archive
            } finally { if (Test-Path $partial) { Remove-Item $partial } }
        }
        python "$workload/prepare.py" $Archive
        if ($LASTEXITCODE) { throw 'CIFAR-10 subset preparation failed' }
    }
    docker build -t worldsweep/cifar10-smoke:local $workload
    if ($LASTEXITCODE) { throw 'Workload image build failed' }
    $image = docker image inspect --format '{{.Id}}' worldsweep/cifar10-smoke:local
    if ($LASTEXITCODE) { throw 'Cannot resolve workload image ID' }
    go build -o "$runtime/" ./cmd/worldsweep ./cmd/worldsweep-inbox
    if ($LASTEXITCODE) { throw 'Local service build failed' }
    if (!(Test-Path 'bin/worldsweep-mcp.exe')) {
        go build -o ./bin/ ./cmd/worldsweep-mcp
        if ($LASTEXITCODE) { throw 'MCP adapter build failed' }
    }
    docker compose up -d --wait postgres
    if ($LASTEXITCODE) { throw 'Postgres startup failed' }
    $dbPort = if ($env:WORLDSWEEP_DB_PORT) { $env:WORLDSWEEP_DB_PORT } else { '55432' }
    $password = [uri]::EscapeDataString($env:WORLDSWEEP_DB_PASSWORD)
    $env:WORLDSWEEP_DATABASE_URL = "postgres://worldsweep:${password}@127.0.0.1:${dbPort}/worldsweep?sslmode=disable"
    $base = "http://127.0.0.1:$ApiPort"
    $env:WORLDSWEEP_WEBHOOK_URL = "http://127.0.0.1:$InboxPort/completion"
    $children += Start-Process "$runtime/worldsweep-inbox.exe" -NoNewWindow -PassThru -ArgumentList '-addr',"127.0.0.1:$InboxPort",'-api',$base
    $api = Start-Process "$runtime/worldsweep.exe" -NoNewWindow -PassThru -ArgumentList '-addr',"127.0.0.1:$ApiPort"
    $children += $api
    $deadline = (Get-Date).AddSeconds(20)
    do {
        if ($api.HasExited -or (Get-Date) -gt $deadline) { throw 'API startup failed' }
        try { $health = Invoke-RestMethod "$base/healthz" -TimeoutSec 1 } catch { Start-Sleep -Milliseconds 250 }
    } until ($health.status -eq 'ok')
    $children += Start-Process "$runtime/worldsweep.exe" -NoNewWindow -PassThru -ArgumentList '-worker-image',$image,'-watch'
    Write-Host "API: $base   Reports: $runtime/inbox   Ctrl+C stops local services."
    while ($true) {
        foreach ($child in $children) {
            if ($child.HasExited) { throw "Local service $($child.Id) exited: $($child.ExitCode)" }
        }
        Start-Sleep -Seconds 1
    }
} finally {
    foreach ($child in $children) { if (!$child.HasExited) { $child.Kill() } }
    Pop-Location
}
