param(
    [Parameter(Mandatory = $true)]
    [ValidateSet('create-skill')]
    [string]$Feature,
    [string]$RepositoryRoot = (Resolve-Path (Join-Path $PSScriptRoot '../../../..')).Path
)

$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path -LiteralPath $RepositoryRoot).Path
$evidenceRoot = Join-Path $repo 'artifacts/verify-skill-web'
$statePath = Join-Path $evidenceRoot 'current-run.json'
if (-not (Test-Path -LiteralPath $statePath)) {
    throw "No current verification run. Run run-verification.ps1 serve first."
}
$state = Get-Content -Raw -LiteralPath $statePath | ConvertFrom-Json
$artifactDir = Join-Path $evidenceRoot $Feature
New-Item -ItemType Directory -Force -Path $artifactDir | Out-Null

$nodeScript = Join-Path $PSScriptRoot 'cdp-drive.mjs'
& node $nodeScript $Feature $state.baseUrl $state.password $artifactDir
if ($LASTEXITCODE -ne 0) {
    throw "Browser drive failed for feature $Feature"
}

$result = Get-Content -Raw -LiteralPath (Join-Path $artifactDir 'browser.json') | ConvertFrom-Json
$proof = [ordered]@{
    feature = $Feature
    runId = Split-Path -Leaf $state.workDir
    baseUrl = $state.baseUrl
    evidenceDirectory = $artifactDir
    browser = $result
}
$proof | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath (Join-Path $artifactDir 'proof.json') -Encoding utf8NoBOM
$proof | ConvertTo-Json -Depth 6
