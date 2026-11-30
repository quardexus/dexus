# PowerShell script to aggregate coverage data
$ErrorActionPreference = "Stop"

"mode: set" | Out-File -FilePath coverage.out -Encoding utf8

$packages = (go list ./... | Where-Object { $_ -notlike "*_test" -and $_ -notlike "*/tests/*" }) -join ','
if ([string]::IsNullOrEmpty($packages)) {
    Write-Host "No packages found to cover."
    exit 1
}

$testDirs = go list ./tests/...
foreach ($d in $testDirs) {
    go test -coverprofile=profile.out -covermode=atomic $d -coverpkg=$packages
    if (Test-Path profile.out) {
        (Get-Content profile.out | Where-Object { $_ -notmatch "mode: set" }) | Add-Content -Path coverage.out
        Remove-Item profile.out
    }
}
$ErrorActionPreference = "Stop"

"mode: set" | Out-File -FilePath coverage.out -Encoding utf8

$packages = (go list ./... | Where-Object { $_ -notlike "*_test" -and $_ -notlike "*/tests/*" }) -join ','
if ([string]::IsNullOrEmpty($packages)) {
    Write-Host "No packages found to cover."
    exit 1
}

$testDirs = go list ./tests/...
foreach ($d in $testDirs) {
    go test -coverprofile=profile.out -covermode=atomic $d -coverpkg=$packages
    if (Test-Path profile.out) {
        (Get-Content profile.out | Where-Object { $_ -notmatch "mode: set" }) | Add-Content -Path coverage.out
        Remove-Item profile.out
    }
}
