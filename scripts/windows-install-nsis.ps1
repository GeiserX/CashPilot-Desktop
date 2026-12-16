<#
.SYNOPSIS
Puts makensis on PATH for the rest of a GitHub Actions job.

.DESCRIPTION
wails build -nsis skips the installer with only a warning when makensis is
missing, so CI and the release run this first. It uses a makensis already on
PATH or in Program Files (x86)\NSIS. Otherwise it downloads NSIS 3.13, checks
its SHA-256 and installs it silently. NSIS is an x86 program, so on
windows-11-arm it runs emulated, which is enough to build the Arm installer.
#>
$ErrorActionPreference = 'Stop'
$found = Get-Command makensis.exe -CommandType Application -ErrorAction SilentlyContinue
if ($found) { Write-Host "makensis: $($found.Source)"; return }
$nsis = Join-Path ${env:ProgramFiles(x86)} 'NSIS'
$makensis = Join-Path $nsis 'makensis.exe'
if (-not (Test-Path -LiteralPath $makensis -PathType Leaf)) {
    $version = '3.13'
    $filename = "nsis-$version-setup.exe"
    $url = "https://downloads.sourceforge.net/project/nsis/NSIS%203/$version/$filename"
    $installer = Join-Path $env:RUNNER_TEMP $filename
    $expectedHash = 'db9a1038bbc0e53fef24f423fd609979bd578e942f1be1198db186d1c42652a3'

    curl.exe --fail --silent --show-error --location --proto-redir '=https' `
        --retry 3 --retry-all-errors --connect-timeout 15 --max-time 60 --output $installer $url
    if ($LASTEXITCODE -ne 0) { throw "NSIS $version download failed (curl exit code $LASTEXITCODE)" }

    $actualHash = (Get-FileHash -LiteralPath $installer -Algorithm SHA256).Hash
    if ($actualHash -ne $expectedHash) { throw "NSIS $version SHA-256 mismatch: expected $expectedHash, got $actualHash" }

    $setup = Start-Process -FilePath $installer -ArgumentList '/S' -Wait -PassThru
    if ($setup.ExitCode -ne 0) { throw "NSIS $version setup failed (exit code $($setup.ExitCode))" }
}
if (-not (Test-Path -LiteralPath $makensis -PathType Leaf)) { throw "makensis.exe is not in $nsis" }
Write-Host "makensis: $makensis"
Add-Content -Path $env:GITHUB_PATH -Value $nsis
