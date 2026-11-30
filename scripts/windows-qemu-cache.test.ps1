#requires -Version 7.0
. (Join-Path $PSScriptRoot 'windows-common.ps1')

function New-QemuCacheFixture {
    param([string]$Directory, [string]$Fingerprint)
    [void][IO.Directory]::CreateDirectory($Directory)
    $files = foreach ($name in @('qemu-system-x86_64.exe', 'qemu-img.exe', 'build-packages.txt', 'build-source-packages.txt')) {
        $path = Join-Path $Directory $name
        [IO.File]::WriteAllText($path, "$name $Fingerprint")
        @{ name = $name; sha256 = (Get-FileHash -LiteralPath $path -Algorithm SHA256).Hash }
    }
    @{ fingerprint = $Fingerprint; files = @($files) } | ConvertTo-Json -Depth 4 |
        Set-Content -LiteralPath (Join-Path $Directory 'cage-build.json')
}

$root = Join-Path (Get-WindowsWorkbenchTestBase) ('cage-qemu-cache-test-' + [guid]::NewGuid().ToString('N'))
[void][IO.Directory]::CreateDirectory($root)
try {
    $first = 'a' * 64
    $second = 'b' * 64
    $cached = Join-Path $root 'qemu-cache'
    $candidate = Join-Path $root 'candidate'
    New-QemuCacheFixture $cached $first
    New-QemuCacheFixture $candidate $second
    $lock = Enter-WindowsQemuOutputLock $cached
    try {
        $busy = $false
        try { [IO.File]::Open("$cached.lock", 'Open', 'ReadWrite', 'None').Dispose() }
        catch [IO.IOException] { $busy = $true }
        if (-not $busy) { throw 'The cache lock permitted a concurrent writer.' }

        $rejected = $false
        try { Publish-WindowsQemuRuntime -StagedDirectory "$candidate-missing" -Directory $cached -ManagedCache }
        catch [IO.IOException] { $rejected = $true }
        if (-not $rejected -or -not (Test-WindowsQemuBuildManifest $cached $first)) {
            throw 'A failed publish did not restore the previous verified runtime.'
        }

        # Simulate interruption after copying the new manifest over the old files.
        Copy-Item -LiteralPath (Join-Path $candidate 'cage-build.json') -Destination $cached -Force
        if (Test-WindowsQemuBuildManifest $cached $second) { throw 'A mixed cache passed manifest validation.' }
        Publish-WindowsQemuRuntime -StagedDirectory $candidate -Directory $cached -ManagedCache
        if (-not (Test-WindowsQemuBuildManifest $cached $second) -or (Test-Path -LiteralPath $candidate)) {
            throw 'The cache did not recover by publishing the verified candidate directory.'
        }
        $unowned = Join-Path $root 'unowned'
        [void][IO.Directory]::CreateDirectory($unowned)
        $notes = Join-Path $unowned 'notes.txt'
        [IO.File]::WriteAllText($notes, 'keep')
        New-QemuCacheFixture $candidate $first
        $rejected = $false
        try { Publish-WindowsQemuRuntime -StagedDirectory $candidate -Directory $unowned }
        catch { $rejected = $_.Exception.Message -like 'Choose an empty directory*' }
        if (-not $rejected -or [IO.File]::ReadAllText($notes) -ne 'keep') { throw 'A custom QEMU output replaced an unrelated directory.' }
    } finally { $lock.Dispose() }
    (Enter-WindowsQemuOutputLock $cached).Dispose()

    $log = Join-Path $root 'compiler-preflight.log'
    $diagnostic = @{LogPath = $log; ExitCode = 1; MsysDirectory = 'D:\msys64\'; SystemDirectory = 'C:\Windows\System32'}
    @('fake local compiler detail', 'Preflight: CC compile/link exited with 3221225781 (0xC0000135).') | Set-Content -LiteralPath $log
    $loader = Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $false
    if ($loader -notlike '*CC compile/link exited with*0xC0000135*' -or $loader -notlike "*$log*" -or
        $loader -like '*fake local compiler detail*' -or $loader -like '*zlib1.dll*') {
        throw 'Missing-DLL diagnosis must show the status and log path without echoing compiler output or assuming zlib.'
    }
    $shadow = Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $true
    if ($shadow -notlike "*zlib1.dll from C:\Windows\System32*" -or $shadow -notlike "*'gcc -BD:/msys64/ucrt64/bin/'*") {
        throw 'Possible System32 zlib conflict lacks the installation-specific workaround.'
    }
    'as.exe: returned 1 exit status' | Set-Content -LiteralPath $log
    if ((Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $true) -notlike "*'gcc -BD:/msys64/ucrt64/bin/'*") {
        throw 'An assembler failure beside a System32 zlib1.dll lacked the -B workaround.'
    }
    'ld.exe: cannot find -lfoo' | Set-Content -LiteralPath $log
    if ((Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $true) -like '*zlib1.dll*') {
        throw 'An unrelated compiler error should not be attributed to a system DLL.'
    }
    $downloads = Join-Path $root 'downloads'
    $script:downloadContent = 'truncated payload'
    # Exercise the built-in download path offline: without Node on the lookup,
    # Get-VerifiedDependency uses the Invoke-WebRequest stub below instead of
    # fetch-build-artifact.mjs, whose behavior fetch-build-artifact.test.mjs covers.
    function Get-BuildCommand {
        param([string[]]$Names, [switch]$Optional)
        if ($Names -contains 'node') { return $null }
        throw "Unexpected build tool lookup in the dependency test: $($Names -join ', ')"
    }
    function Invoke-WebRequest {
        param($Uri, $OutFile, $TimeoutSec, $MaximumRedirection)
        [IO.File]::WriteAllText($OutFile, $script:downloadContent)
    }
    $verifiedContent = 'verified payload'
    $dependency = @{
        url = 'https://example.com/keymaps.tar.gz'
        file = 'keymaps.tar.gz'
        algorithm = 'SHA256'
        hash = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData([Text.Encoding]::UTF8.GetBytes($verifiedContent)))
    }
    $rejected = $false
    try { $null = Get-VerifiedDependency $dependency $downloads }
    catch { $rejected = $_.Exception.Message -like 'Downloaded dependency checksum mismatch*' }
    if (-not $rejected -or @(Get-ChildItem -LiteralPath $downloads -Force).Count) { throw 'A failed download left an unverified cache entry.' }
    $script:downloadContent = $verifiedContent
    $archive = Get-VerifiedDependency $dependency $downloads
    if ([IO.File]::ReadAllText($archive) -ne $verifiedContent) { throw 'The verified download was not published on retry.' }

    $gitHubUrl = 'https://github.com/qemu/qemu/releases/download/v1/qemu.tar.gz'
    $mirrored = 'https://mirror.example.com/https://github.com/qemu/qemu/releases/download/v1/qemu.tar.gz'
    if ((Resolve-GitHubMirrorUrl $gitHubUrl 'https://mirror.example.com/') -cne $mirrored -or
        (Resolve-GitHubMirrorUrl $gitHubUrl ' ') -cne $gitHubUrl -or
        (Resolve-GitHubMirrorUrl $dependency.url 'https://mirror.example.com') -cne $dependency.url) {
        throw 'CAGE_GITHUB_MIRROR must prefix only GitHub HTTPS URLs.'
    }
    foreach ($mirror in @('http://insecure.example.com', 'https://user:pass@mirror.example.com', 'https://mirror.example.com/?q=1', 'https://mirror.example.com/#frag', 'mirror.example.com')) {
        $rejected = $false
        try { $null = Resolve-GitHubMirrorUrl $gitHubUrl $mirror }
        catch { $rejected = $_.Exception.Message -like 'CAGE_GITHUB_MIRROR must be an HTTPS URL*' }
        if (-not $rejected) { throw "An unsafe CAGE_GITHUB_MIRROR was accepted: $mirror" }
    }

    $previousMirror = $env:CAGE_GITHUB_MIRROR
    $env:CAGE_GITHUB_MIRROR = 'https://mirror.example.com/'
    try {
        $script:requestedUris = @()
        $sourceTar = [Text.Encoding]::UTF8.GetBytes('pinned qemu source tar')
        $gzipped = [IO.MemoryStream]::new()
        $compressor = [IO.Compression.GZipStream]::new($gzipped, [IO.Compression.CompressionMode]::Compress, $true)
        $compressor.Write($sourceTar, 0, $sourceTar.Length)
        $compressor.Dispose()
        function Invoke-WebRequest {
            param($Uri, $OutFile, $TimeoutSec, $MaximumRedirection)
            $script:requestedUris += $Uri
            if ($OutFile -like '*.tar.gz') { [IO.File]::WriteAllBytes($OutFile, $gzipped.ToArray()) }
            else { [IO.File]::WriteAllText($OutFile, $verifiedContent) }
        }
        # Get-BuildCommand throws on a git lookup, so falling back to Git fails the test.
        $source = [pscustomobject]@{
            file = 'qemu-source.tar'
            archiveUrl = $gitHubUrl
            hash = [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($sourceTar)).ToLowerInvariant()
        }
        $sourceArchive = Get-VerifiedGitArchive $source (Join-Path $root 'source-mirror')
        if (($script:requestedUris -join ' ') -cne $mirrored -or -not [Linq.Enumerable]::SequenceEqual([byte[]][IO.File]::ReadAllBytes($sourceArchive), [byte[]]$sourceTar)) {
            throw 'The QEMU release source archive did not download through CAGE_GITHUB_MIRROR.'
        }
        $script:requestedUris = @()
        $gitHubDependency = $dependency.Clone()
        $gitHubDependency.url = 'https://github.com/example/keymaps/releases/download/v1/keymaps.tar.gz'
        $null = Get-VerifiedDependency $gitHubDependency (Join-Path $root 'downloads-mirror')
        if (($script:requestedUris -join ' ') -cne ('https://mirror.example.com/' + $gitHubDependency.url)) {
            throw 'The Invoke-WebRequest dependency download did not use CAGE_GITHUB_MIRROR.'
        }
    } finally { $env:CAGE_GITHUB_MIRROR = $previousMirror }
    if ($IsWindows) {
        # Verify Windows fallback to Invoke-WebRequest when the shared curl fetcher fails (e.g. Schannel revocation offline).
        $fallbackDir = Join-Path $root 'downloads-fallback'
        $fallbackCalled = $false
        function Get-BuildCommand {
            param([string[]]$Names, [switch]$Optional)
            if ($Names -contains 'node') { return 'node.exe' }
            throw "Unexpected build tool lookup: $($Names -join ', ')"
        }
        function Invoke-BuildTool {
            param([string]$Tool, [string[]]$Arguments)
            $script:fallbackCalled = $true
            throw 'node.exe failed with exit code 1 (CRYPT_E_REVOCATION_OFFLINE)'
        }
        $fallbackArchive = Get-VerifiedDependency $dependency $fallbackDir
        if (-not $script:fallbackCalled -or [IO.File]::ReadAllText($fallbackArchive) -ne $verifiedContent) {
            throw 'Get-VerifiedDependency did not fall back to Invoke-WebRequest after shared downloader failure.'
        }
    }
    Write-Output 'PASS: QEMU cache locking, rollback, interrupted rebuild recovery, custom output ownership, compiler preflight diagnosis, dependency retry, and GitHub mirror downloads.'
} finally { Remove-Item -LiteralPath $root -Recurse -Force }
