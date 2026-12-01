#requires -Version 7.0
# Builds this release's Windows update patches (user, 2026-12-01: an update
# downloads what changed, not the 400 MB installer). For each of the last
# -Count releases before VERSION that published a Windows installer:
#   - downloads that installer and checks it against the release's digest,
#   - extracts its programs folder with 7-Zip, as package-windows-full.ps1 does,
#   - writes Cage-<version>-windows-amd64-patch-from-<old>.zip with
#     cmd/cage-patch (internal/appupdate/patch),
# and adds each patch to the SHA256SUMS beside it. The App uses a patch only
# with this release's update installer (package-windows.ps1); a release
# without a patch from the running version updates with the full installer.
# A previous release that cannot be read is skipped, never fatal: the patch
# is an optimisation. Only a patch that passed its check reaches the output.
[CmdletBinding()]
param(
    # This release's programs folder, with its Cage.install-files.json.
    [string]$AppDirectory,
    [string]$OutputDirectory,
    [string]$ReleaseRepository = $env:GITHUB_REPOSITORY,
    [ValidateRange(1, 10)][int]$Count = 3
)
. (Join-Path $PSScriptRoot 'windows-common.ps1')
$repository = Split-Path $PSScriptRoot -Parent
$version = Get-CageVersion $repository
if (-not $AppDirectory) { $AppDirectory = Join-Path $repository '_output/windows-amd64/app' }
if (-not $OutputDirectory) { $OutputDirectory = Join-Path $repository "_output/releases/$version/windows" }
$AppDirectory = [IO.Path]::GetFullPath($AppDirectory)
$OutputDirectory = [IO.Path]::GetFullPath($OutputDirectory)
if ($ReleaseRepository -notmatch '^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$') { throw 'Pass -ReleaseRepository owner/name.' }
if ((Get-Content -LiteralPath (Join-Path $AppDirectory 'version.txt') -Raw).Trim() -ne $version) { throw 'The programs folder is not this VERSION.' }
if (-not (Test-Path -LiteralPath (Join-Path $AppDirectory 'Cage.install-files.json') -PathType Leaf)) { throw 'The programs folder has no Cage.install-files.json; package it first.' }
$sevenZip = Get-BuildCommand @('7z.exe', '7zz', '7z')
$gh = Get-BuildCommand @('gh.exe', 'gh')
$windowsPowerShell = Join-Path $env:SystemRoot 'System32/WindowsPowerShell/v1.0/powershell.exe'
$installationFiles = Join-Path $repository 'packaging/windows/installation-files.ps1'

$work = Join-Path $repository '_output/windows-amd64/patches'
if (Test-Path -LiteralPath $work) { Remove-Item -LiteralPath $work -Recurse -Force }
New-Item -ItemType Directory -Path $work -Force | Out-Null
$tool = Join-Path $work 'cage-patch.exe'
Push-Location $repository
try { Invoke-BuildTool (Get-BuildCommand @('go.exe', 'go')) @('build', '-trimpath', '-o', $tool, './cmd/cage-patch') }
finally { Pop-Location }

# Earlier releases, newest first, of the same channel: a release patches
# from releases, a prerelease from both.
$current = [Management.Automation.SemanticVersion]$version
$releases = @()
try {
    $listed = & $gh api "repos/$ReleaseRepository/releases?per_page=100"
    if ($LASTEXITCODE -ne 0) { throw "gh exited with $LASTEXITCODE" }
    $releases = @($listed | ConvertFrom-Json)
} catch {
    Write-Warning "The releases of the repository could not be listed: $($_.Exception.Message)"
    # Handled. GitHub ends a pwsh step with the last exit code.
    $global:LASTEXITCODE = 0
}
$previous = @($releases | Where-Object { -not $_.draft -and $_.tag_name -match '^v(\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?)$' } | ForEach-Object {
        $tagVersion = [Management.Automation.SemanticVersion]$Matches[1]
        $name = "Cage-$($Matches[1])-windows-amd64-setup.exe"
        $asset = @($_.assets | Where-Object { $_.name -eq $name -and $_.state -eq 'uploaded' })
        if ($tagVersion -lt $current -and $asset.Count -eq 1 -and ($current.PreReleaseLabel -or -not $tagVersion.PreReleaseLabel)) {
            [pscustomobject]@{ version = $Matches[1]; semantic = $tagVersion; tag = $_.tag_name; asset = $asset[0] }
        }
    } | Sort-Object semantic -Descending | Select-Object -First $Count)

$sumsPath = Join-Path $OutputDirectory 'SHA256SUMS'
$written = @()
foreach ($release in $previous) {
    $folder = Join-Path $work $release.version
    $name = "Cage-$version-windows-amd64-patch-from-$($release.version).zip"
    $published = Join-Path $OutputDirectory $name
    try {
        # Of an earlier run of this script.
        if (Test-Path -LiteralPath $published) { Remove-Item -LiteralPath $published -Force }
        New-Item -ItemType Directory -Path $folder -Force | Out-Null
        & $gh release download $release.tag --repo $ReleaseRepository --pattern $release.asset.name --dir $folder
        if ($LASTEXITCODE -ne 0) { throw 'download failed' }
        $installer = Join-Path $folder $release.asset.name
        $digest = (Get-FileHash -LiteralPath $installer -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($release.asset.digest -and $release.asset.digest -ne "sha256:$digest") { throw 'the installer differs from its release digest' }
        $extracted = Join-Path $folder 'extracted'
        Invoke-BuildTool $sevenZip @('x', '-tNsis', '-bso0', '-bsp0', "-o$extracted", $installer)
        $roots = @(Get-ChildItem -LiteralPath $extracted -Directory | Where-Object { Test-Path -LiteralPath (Join-Path $_.FullName 'Cage.install-id') })
        if ($roots.Count -ne 1) { throw 'no single programs folder in the installer' }
        $old = $roots[0].FullName
        if ((Get-Content -LiteralPath (Join-Path $old 'version.txt') -Raw).Trim() -ne $release.version) { throw 'the installer is another version' }
        $patch = Join-Path $folder $name
        Invoke-BuildTool $tool @('build', '-old', $old, '-new', $AppDirectory, '-from', $release.version, '-to', $version, '-out', $patch)
        # Applied once here, the result must be this release's folder. An
        # installation's file list is the installer's own, not the package's:
        # the installer's script writes it here too, as it does on a PC.
        [IO.File]::WriteAllText((Join-Path $old 'Uninstall.exe'), 'uninstaller')
        Invoke-BuildTool $windowsPowerShell @('-NoProfile', '-NonInteractive', '-ExecutionPolicy', 'Bypass', '-File', $installationFiles,
            '-Operation', 'prepare', '-Target', $old, '-Source', (Join-Path $folder 'no-previous-installation'),
            '-Receipt', (Join-Path $folder 'receipt.json'))
        $check = Join-Path $folder 'check'
        Invoke-BuildTool $tool @('apply', '-patch', $patch, '-install', $old, '-stage', $check, '-from', $release.version, '-to', $version)
        Move-Item -LiteralPath $patch -Destination $published
        $written += $published
    } catch {
        Write-Warning "No patch from $($release.version): $($_.Exception.Message)"
        $global:LASTEXITCODE = 0
    } finally {
        if (Test-Path -LiteralPath $folder) { Remove-Item -LiteralPath $folder -Recurse -Force -ErrorAction SilentlyContinue }
    }
}
foreach ($patch in $written) {
    Add-Content -LiteralPath $sumsPath -Value ((Get-FileHash -LiteralPath $patch -Algorithm SHA256).Hash.ToLowerInvariant() + '  ' + [IO.Path]::GetFileName($patch))
    Write-Host ("Patch {0}: {1:N1} MB" -f [IO.Path]::GetFileName($patch), ((Get-Item -LiteralPath $patch).Length / 1MB))
}
if (-not $written) { Write-Warning 'No update patch was built; every update of this release uses the full installer.' }
