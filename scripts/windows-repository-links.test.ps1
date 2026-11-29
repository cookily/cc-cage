#requires -Version 7.0
. (Join-Path $PSScriptRoot 'windows-common.ps1')

function Assert-LinksRejected {
    param([string]$Repository, [string]$Reason)
    $rejected = $false
    try { Assert-WindowsRepositoryLinks $Repository }
    catch { $rejected = $_.Exception.Message -like '*link-windows.ps1*' }
    if (-not $rejected) { throw "Placeholder links passed the build check: $Reason" }
}

$root = Join-Path (Get-WindowsWorkbenchTestBase) ('cage-repository-links-test-' + [guid]::NewGuid().ToString('N'))
$plain = "$root-plain"
[void][IO.Directory]::CreateDirectory($root)
[void][IO.Directory]::CreateDirectory($plain)
try {
    $git = Get-BuildCommand @('git')
    Invoke-BuildTool $git @('-C', $root, 'init', '--quiet')
    Invoke-BuildTool $git @('-C', $root, 'config', 'core.symlinks', 'false')
    Invoke-BuildTool $git @('-C', $root, 'config', 'core.autocrlf', 'false')
    $images = Join-Path $root 'templates/_images'
    [void][IO.Directory]::CreateDirectory($images)
    $image = Join-Path $images 'debian-13.yaml'
    [IO.File]::WriteAllText($image, "images: []`n")
    Invoke-BuildTool $git @('-C', $root, 'add', '--', 'templates/_images/debian-13.yaml')
    # A link to a link, as in Lima's templates.
    $entries = @(@('templates/_images/debian.yaml', 'debian-13.yaml'), @('templates/debian.yaml', '_images/debian.yaml'))
    foreach ($entry in $entries) {
        $blobFile = Join-Path $root 'link-target'
        [IO.File]::WriteAllText($blobFile, $entry[1])
        $blob = (& $git -C $root hash-object -w -- $blobFile).Trim()
        Remove-Item -LiteralPath $blobFile
        Invoke-BuildTool $git @('-C', $root, 'update-index', '--add', '--cacheinfo', "120000,$blob,$($entry[0])")
    }
    Invoke-BuildTool $git @('-C', $root, 'checkout', '--quiet', '--', 'templates')
    $link = Join-Path $root 'templates/debian.yaml'
    if ([IO.File]::ReadAllText($link) -ne '_images/debian.yaml') { throw 'The fixture did not produce a Git link placeholder.' }
    Assert-LinksRejected $root 'fresh checkout'

    & (Join-Path $PSScriptRoot 'link-windows.ps1') -Repository $root
    Assert-WindowsRepositoryLinks $root
    if ([IO.File]::ReadAllText($link) -ne "images: []`n") { throw 'The chained link did not resolve to the real template.' }

    # Git replaces an updated target with a new file; the old hard link is stale.
    Remove-Item -LiteralPath $image
    [IO.File]::WriteAllText($image, "images: [updated]`n")
    Assert-LinksRejected $root 'stale hard link'
    & (Join-Path $PSScriptRoot 'link-windows.ps1') -Repository $root
    Assert-WindowsRepositoryLinks $root

    & (Join-Path $PSScriptRoot 'link-windows.ps1') -Repository $root -Undo
    if ([IO.File]::ReadAllText($link) -ne '_images/debian.yaml') { throw 'Undo did not restore the Git placeholder.' }
    if ([IO.File]::ReadAllText($image) -ne "images: [updated]`n") { throw 'Undo changed the shared link target.' }
    Assert-LinksRejected $root 'undone links'

    if (@(Get-WindowsRepositoryLinks $plain).Count -ne 0) { throw 'A directory without Git metadata reported repository links.' }
    Assert-WindowsRepositoryLinks $plain
} finally {
    Remove-Item -LiteralPath $root, $plain -Recurse -Force -ErrorAction SilentlyContinue
}
