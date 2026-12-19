param(
    [string]$RepositoryRoot = (Get-Location).Path
)

$ErrorActionPreference = 'Stop'
$root = (Resolve-Path -LiteralPath $RepositoryRoot).Path

$specPath = Join-Path $root 'docs/spec.md'
$runtimeCandidates = @(
    'go.mod',
    'package.json',
    'Dockerfile',
    'compose.yaml',
    'compose.yml',
    'docker-compose.yml',
    'Makefile',
    'justfile'
)

$presentRuntimeFiles = @(
    $runtimeCandidates | Where-Object { Test-Path -LiteralPath (Join-Path $root $_) -PathType Leaf }
)

Write-Output "repository=$root"
Write-Output "spec=$([bool](Test-Path -LiteralPath $specPath -PathType Leaf))"

if ($presentRuntimeFiles.Count -eq 0) {
    Write-Output 'implementation=absent'
    Write-Output 'runnable_target=not_established'
    Write-Output 'verification_recipe=blocked'
    Write-Output 'reason=No application build or launch entry exists; specifications and verification scaffolding are not a runnable product.'
    Write-Output 'next=Deliver and run the first application slice before generating real launch, drive, and evidence instructions.'
    exit 2
}

Write-Output "implementation_markers=$($presentRuntimeFiles -join ',')"
Write-Output 'runnable_target=unverified'
Write-Output 'verification_recipe=needs_replacement'
Write-Output 'reason=Implementation artifacts exist, but this bootstrap skill contains no launch contract proved against them.'
Write-Output 'next=Establish how the real app starts and can be driven, then replace this bootstrap skill and prove one mapped feature.'
exit 3
