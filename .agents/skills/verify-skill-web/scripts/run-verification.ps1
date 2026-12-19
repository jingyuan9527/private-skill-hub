param(
    [Parameter(Position = 0)]
    [ValidateSet('serve', 'doctor', 'stop')]
    [string]$Action = 'doctor',
    [string]$RepositoryRoot = (Resolve-Path (Join-Path $PSScriptRoot '../../../..')).Path,
    [string]$EvidenceRoot = ''
)

$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path -LiteralPath $RepositoryRoot).Path
if ([string]::IsNullOrWhiteSpace($EvidenceRoot)) {
    $EvidenceRoot = Join-Path $repo 'artifacts/verify-skill-web'
}
$statePath = Join-Path $EvidenceRoot 'current-run.json'
$logPath = Join-Path $EvidenceRoot 'verification.log'
New-Item -ItemType Directory -Force -Path $EvidenceRoot | Out-Null

function Write-Json($object, [string]$path) {
    $directory = Split-Path -Parent $path
    if (-not (Test-Path -LiteralPath $directory)) {
        New-Item -ItemType Directory -Force -Path $directory | Out-Null
    }
    $object | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath $path -Encoding utf8NoBOM
}

function Read-State {
    if (-not (Test-Path -LiteralPath $statePath)) {
        throw "No verification run is recorded at $statePath"
    }
    return Get-Content -Raw -LiteralPath $statePath | ConvertFrom-Json
}

function Test-PortOwnedBy([int]$processId, [int]$port) {
    $line = Get-NetTCPConnection -State Listen -ErrorAction SilentlyContinue |
        Where-Object { $_.LocalPort -eq $port -and $_.OwningProcess -eq $processId } |
        Select-Object -First 1
    return $null -ne $line
}

function Invoke-Health([string]$baseUrl) {
    $response = Invoke-WebRequest -UseBasicParsing -TimeoutSec 3 -Uri "$baseUrl/healthz"
    if ($response.StatusCode -ne 200 -or $response.Content.Trim() -ne '{"status":"ok"}') {
        throw "healthz returned $($response.StatusCode) $($response.Content)"
    }
    return $response
}

function Remove-RunDirectory([string]$path, [string]$expectedPrefix) {
    if ([string]::IsNullOrWhiteSpace($path)) { return }
    $resolved = [IO.Path]::GetFullPath($path)
    $prefix = [IO.Path]::GetFullPath($expectedPrefix)
    if (-not $resolved.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)) {
        throw "Refusing to remove unexpected verification path: $resolved"
    }
    if (Test-Path -LiteralPath $resolved) {
        Remove-Item -LiteralPath $resolved -Recurse -Force
    }
}

function Start-Verification {
    if (Test-Path -LiteralPath $statePath) {
        $old = Read-State
        if (Get-Process -Id $old.pid -ErrorAction SilentlyContinue) {
            throw "Verification instance PID $($old.pid) is already running. Run stop first."
        }
        Remove-Item -LiteralPath $statePath -Force
    }

    $cache = Join-Path $repo '.tmp/verify-skill-web-go-cache'
    New-Item -ItemType Directory -Force -Path $cache | Out-Null
    $env:GOCACHE = Join-Path $cache 'build'
    $env:GOMODCACHE = Join-Path $cache 'mod'
    $env:GOTELEMETRY = 'off'

    $runId = [Guid]::NewGuid().ToString('N')
    $work = Join-Path ([IO.Path]::GetTempPath()) "skill-web-verify-$runId"
    $data = Join-Path $work 'data'
    New-Item -ItemType Directory -Force -Path $data | Out-Null
    $binary = Join-Path $work 'skill-web.exe'
    $buildLog = Join-Path $work 'build.log'
    Push-Location $repo
    try {
        & go build -o $binary ./cmd/skill-web *> $buildLog
        if ($LASTEXITCODE -ne 0) {
            $buildOutput = Get-Content -Raw -LiteralPath $buildLog -ErrorAction SilentlyContinue
            Add-Content -LiteralPath $logPath -Value ("{0} go build failed: {1}" -f (Get-Date).ToUniversalTime().ToString('o'), $buildOutput)
            throw "go build failed: $buildOutput"
        }
    } finally {
        Pop-Location
    }

    $listener = [Net.Sockets.TcpListener]::new([Net.IPAddress]::Loopback, 0)
    $listener.Start()
    $port = ([Net.IPEndPoint]$listener.LocalEndpoint).Port
    $listener.Stop()
    $address = "127.0.0.1:$port"
    $password = "verify-$runId-only-password"

    $stdout = Join-Path $work 'stdout.log'
    $stderr = Join-Path $work 'stderr.log'
    $env:SKILLS_ACCESS_PASSWORD = $password
    $env:SKILLS_LISTEN_ADDR = $address
    $env:SKILLS_DATA_DIR = $data
    $env:SKILLS_LOCAL_HTTP = '1'
    $env:SKILLS_PUBLIC_BASE_URL = "http://$address"
    Remove-Item Env:SKILLS_ACCESS_PASSWORD_FILE -ErrorAction SilentlyContinue
    Remove-Item Env:SKILLS_TRUSTED_PROXIES -ErrorAction SilentlyContinue
    $process = Start-Process -FilePath $binary -WorkingDirectory $work -WindowStyle Hidden -PassThru `
        -RedirectStandardOutput $stdout -RedirectStandardError $stderr

    $state = [ordered]@{
        pid = $process.Id
        port = $port
        baseUrl = "http://$address"
        dataDir = $data
        workDir = $work
        binary = $binary
        password = $password
        stdout = $stdout
        stderr = $stderr
        startedAt = (Get-Date).ToUniversalTime().ToString('o')
    }
    Write-Json $state $statePath

    try {
        $deadline = (Get-Date).AddSeconds(15)
        do {
            Start-Sleep -Milliseconds 200
            $process.Refresh()
            if ($process.HasExited) {
                throw "skill-web exited before becoming ready with code $($process.ExitCode)"
            }
            try { Invoke-Health $state.baseUrl | Out-Null; $ready = $true } catch { $ready = $false }
        } while (-not $ready -and (Get-Date) -lt $deadline)
        if (-not $ready) { throw "skill-web did not become healthy at $($state.baseUrl)" }
        "Serving $($state.baseUrl) PID=$($state.pid) DATA=$($state.dataDir)"
        $state | ConvertTo-Json -Depth 6
    } catch {
        Add-Content -LiteralPath $logPath -Value ("{0} launch failed: {1}" -f (Get-Date).ToUniversalTime().ToString('o'), $_.Exception.Message)
        try { if (-not $process.HasExited) { Stop-Process -Id $process.Id -Force } } catch {}
        Remove-Item -LiteralPath $statePath -Force -ErrorAction SilentlyContinue
        throw
    }
}

function Doctor-Verification {
    $state = Read-State
    $process = Get-Process -Id ([int]$state.pid) -ErrorAction Stop
    if ($process.HasExited) { throw "Recorded process $($state.pid) has exited" }
    if (-not (Test-PortOwnedBy ([int]$state.pid) ([int]$state.port))) {
        throw "Recorded port $($state.port) is not owned by PID $($state.pid)"
    }
    Invoke-Health $state.baseUrl | Out-Null
    $version = Invoke-RestMethod -TimeoutSec 3 -Uri "$($state.baseUrl)/version"
    if ([string]::IsNullOrWhiteSpace($version.version)) { throw 'version endpoint returned an empty build version' }
    $login = Invoke-WebRequest -UseBasicParsing -TimeoutSec 3 -Uri "$($state.baseUrl)/login"
    if ($login.StatusCode -ne 200 -or $login.Content -notmatch 'type="password"') { throw 'login page is unavailable or lacks password form' }
    if (-not (Test-Path -LiteralPath $state.dataDir -PathType Container)) { throw "recorded data directory is missing: $($state.dataDir)" }
    $result = [ordered]@{
        ok = $true
        pid = $state.pid
        baseUrl = $state.baseUrl
        version = $version.version
        dataDir = $state.dataDir
        health = 'ok'
        login = 'ready'
    }
    $result | ConvertTo-Json -Depth 4
}

function Stop-Verification {
    if (-not (Test-Path -LiteralPath $statePath)) { throw "No recorded verification state at $statePath" }
    $state = Read-State
    $process = Get-Process -Id ([int]$state.pid) -ErrorAction SilentlyContinue
    if ($process) {
        if (-not (Test-PortOwnedBy ([int]$state.pid) ([int]$state.port))) {
            throw "Refusing to stop PID $($state.pid): recorded port $($state.port) is not owned by it"
        }
        Stop-Process -Id ([int]$state.pid) -Force
        $deadline = (Get-Date).AddSeconds(5)
        do { Start-Sleep -Milliseconds 100; $process.Refresh() } while (-not $process.HasExited -and (Get-Date) -lt $deadline)
    }
    $work = [IO.Path]::GetFullPath([string]$state.workDir)
    $tempRoot = [IO.Path]::GetFullPath([IO.Path]::GetTempPath())
    if (-not $work.StartsWith($tempRoot, [StringComparison]::OrdinalIgnoreCase) -or -not (Split-Path -Leaf $work).StartsWith('skill-web-verify-')) {
        throw "Refusing to remove unexpected scratch directory: $work"
    }
    if (Test-Path -LiteralPath $work) { Remove-Item -LiteralPath $work -Recurse -Force }
    Remove-Item -LiteralPath $statePath -Force
    "Stopped PID $($state.pid) and removed scratch state. Evidence remains under $EvidenceRoot."
}

switch ($Action) {
    'serve' { Start-Verification }
    'doctor' { Doctor-Verification }
    'stop' { Stop-Verification }
}
