# PowerShell script to collect Go test coverage across all packages
$ErrorActionPreference = "Stop"

$packages = (go list ./... | Where-Object { $_ -notlike "*/tests*" -and $_ -notlike "*/cmd/dexus" }) -join ','
if ([string]::IsNullOrEmpty($packages)) {
    Write-Host "No packages found to cover."
    exit 1
}

& go test "-coverprofile=coverage.out" "-covermode=atomic" "-coverpkg=$packages" ./...
if ($LASTEXITCODE -ne 0) {
    exit $LASTEXITCODE
}
