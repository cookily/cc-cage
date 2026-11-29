#requires -Version 7.0
# Restores the Git symbolic links of a checkout made without symbolic link
# support. Hard links (files) and junctions (directories) need neither
# Developer Mode nor administrator rights. -Undo writes Git's placeholders back.
[CmdletBinding()]
param(
    [string]$Repository = (Split-Path $PSScriptRoot -Parent),
    [switch]$Undo
)
. (Join-Path $PSScriptRoot 'windows-common.ps1')

$Repository = [IO.Path]::GetFullPath($Repository)
$links = @(Get-WindowsRepositoryLinks $Repository)
if ($links.Count -eq 0) {
    Write-Host 'No Git symbolic links were found in this checkout.'
    return
}
if ($Undo) {
    $git = Get-BuildCommand @('git')
    # Git removes each file before writing it, so the shared targets are kept.
    Invoke-BuildTool $git (@('-C', $Repository, 'restore', '--') + @($links | ForEach-Object { $_.Path }))
    Write-Host "Restored $($links.Count) link entries to the state recorded by Git."
    return
}
$restored = @(foreach ($link in $links) {
    if (Test-WindowsRepositoryLink $link) { continue }
    $target = Get-Item -LiteralPath $link.Destination -Force -ErrorAction SilentlyContinue
    if (-not $target) { throw "The target of $($link.Path) is missing: $($link.Target)" }
    if (Test-Path -LiteralPath $link.Source -PathType Container) {
        $existing = Get-Item -LiteralPath $link.Source -Force
        if (-not ($existing.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw "Refusing to replace the directory $($link.Path)." }
    }
    if ($target -is [IO.DirectoryInfo]) {
        Remove-Item -LiteralPath $link.Source -Force -ErrorAction SilentlyContinue
        New-Item -ItemType Junction -Path $link.Source -Target $target.FullName | Out-Null
    } else {
        $temporary = $link.Source + '.cage-link-' + [guid]::NewGuid().ToString('N')
        New-Item -ItemType HardLink -Path $temporary -Target $target.FullName | Out-Null
        try { [IO.File]::Move($temporary, $link.Source, $true) }
        finally { Remove-Item -LiteralPath $temporary -Force -ErrorAction SilentlyContinue }
    }
    $link.Path
})
Assert-WindowsRepositoryLinks $Repository
if ($restored.Count -eq 0) {
    Write-Host "All $($links.Count) Git symbolic links already match their targets."
    return
}
Write-Host "Restored $($restored.Count) of $($links.Count) Git symbolic links with hard links or junctions."
Write-Warning ('git status now lists these files as modified. If git pull or a branch switch reports local changes in them, ' +
    'run .\scripts\link-windows.ps1 -Undo first, then run .\scripts\link-windows.ps1 again.')
