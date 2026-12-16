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
    foreach ($case in @(@('CC', 'gcc -print-prog-name=cc1'), @('CXX', 'g++ -print-prog-name=cc1plus'))) {
        $summary = "Preflight: $($case[0]) compile/link exited with 1 (0x00000001)."
        $summary | Set-Content -LiteralPath $log
        $hint = Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $false
        if (!$hint.Contains($case[1]) -or $hint.Contains('0xC0000135')) {
            throw 'An unexplained GCC driver failure should identify the matching front end without guessing its status.'
        }
        @('error: unexpected token', $summary) | Set-Content -LiteralPath $log
        if ((Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $false).Contains('-print-prog-name')) {
            throw 'A reported compiler error should lead to the compiler log.'
        }
    }
    'as.exe: returned 1 exit status' | Set-Content -LiteralPath $log
    if ((Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $true) -notlike "*'gcc -BD:/msys64/ucrt64/bin/'*") {
        throw 'An assembler failure beside a System32 zlib1.dll lacked the -B workaround.'
    }
    'ld.exe: cannot find -lfoo' | Set-Content -LiteralPath $log
    if ((Get-WindowsCompilerPreflightError @diagnostic -SystemZlib $true) -like '*zlib1.dll*') {
        throw 'An unrelated compiler error should not be attributed to a system DLL.'
    }
    $environmentChecked = ''
    if ($IsWindows -and $env:CAGE_MSYS2_ROOT) {
        # Issue #1370: the native compiler check must receive caller CC and CXX
        # exactly as set, whether or not MSYS2's path heuristic would rewrite them.
        $msys = [IO.Path]::GetFullPath($env:CAGE_MSYS2_ROOT)
        $uclib = Join-Path $msys 'ucrt64/bin'
        $bin = ($uclib -replace '\\', '/') + '/'
        $stage = Join-Path $root 'preflight'
        [void][IO.Directory]::CreateDirectory($stage)
        $recorder = Join-Path $stage 'record-compiler.py'
        @'
import json, os, subprocess, sys
from pathlib import Path
variable, *arguments = sys.argv[1:]
seen = {name: os.environ.get(name) for name in (variable, "CAGE_TEST_KEEP", "CCACHE_DIR")}
Path(sys.argv[0]).with_name(f"{variable}.json").write_text(json.dumps(seen), encoding="utf-8")
compiler = Path(sys.executable).with_name("g++.exe" if variable == "CXX" else "gcc.exe")
sys.exit(subprocess.call([str(compiler), *arguments]))
'@ | Set-Content -LiteralPath $recorder -Encoding ascii
        # CC: drive-qualified path with native quoting and backslashes. CXX: a valid
        # current-drive root path (/msys64/...), which MSYS2 would otherwise
        # rewrite into a missing file; bash therefore starts on the MSYS2 drive.
        $expected = @{
            CC = "`"$(Join-Path $uclib 'python.exe')`" `"$recorder`" CC -B$bin"
            CXX = "$($bin.Substring(2))python.exe `"$($recorder -replace '\\', '/')`" CXX -B$bin"
        }
        $saved = @{}
        foreach ($name in @('CC', 'CXX', 'CCACHE_DIR', 'CAGE_TEST_KEEP', 'MSYS2_ENV_CONV_EXCL', 'MSYSTEM', 'PATH')) {
            $saved[$name] = [Environment]::GetEnvironmentVariable($name)
        }
        Push-Location -LiteralPath $msys
        try {
            $env:CC = $expected.CC
            $env:CXX = $expected.CXX
            $env:CCACHE_DIR = $env:CAGE_TEST_KEEP = '/usr'
            $env:MSYS2_ENV_CONV_EXCL = 'CAGE_TEST_KEEP='
            $env:MSYSTEM = 'UCRT64'
            $env:PATH = "$uclib;$(Join-Path $msys 'usr/bin');$($saved.PATH)"
            $preflight = & {
                $ErrorActionPreference = 'Continue'
                $output = & (Join-Path $msys 'usr/bin/bash.exe') --noprofile --norc (Join-Path $PSScriptRoot 'build-qemu-windows.sh') preflight $stage 2>&1 | ForEach-Object { "$_" }
                @{ Exit = $LASTEXITCODE; Output = $output -join "`n" }
            }
        } finally {
            Pop-Location
            foreach ($name in $saved.Keys) {
                # PowerShell converts an untyped null to an empty string for this .NET call.
                # An absent compiler override must stay absent for the QEMU fingerprint.
                if ($null -eq $saved[$name]) {
                    [Environment]::SetEnvironmentVariable($name, [NullString]::Value)
                } else {
                    [Environment]::SetEnvironmentVariable($name, $saved[$name])
                }
            }
        }
        foreach ($name in $saved.Keys) {
            $actual = [Environment]::GetEnvironmentVariable($name)
            if (($null -eq $saved[$name]) -ne ($null -eq $actual) -or $saved[$name] -cne $actual) {
                throw "The compiler preflight test changed the caller's $name."
            }
        }
        if ($preflight.Exit -ne 0) { throw "The QEMU compiler preflight rejected caller CC and CXX:`n$($preflight.Output)" }
        foreach ($variable in @('CC', 'CXX')) {
            $seen = Get-Content -LiteralPath (Join-Path $stage "$variable.json") -Raw | ConvertFrom-Json
            if ($seen.$variable -cne $expected[$variable]) { throw "The native compiler check received a rewritten $variable`: $($seen.$variable)" }
        }
        if ($seen.CAGE_TEST_KEEP -cne '/usr') { throw "The caller's MSYS2_ENV_CONV_EXCL entries were dropped." }
        if ($seen.CCACHE_DIR -ceq '/usr') { throw 'Only CC and CXX may skip MSYS2 path conversion, but CCACHE_DIR did too.' }
        Invoke-BuildTool (Join-Path $msys 'usr/bin/bash.exe') @(
            '--noprofile', '--norc', (Join-Path $PSScriptRoot 'qemu-wheel-cache.test.sh'), (Join-Path $root 'wheel-test')
        )
        $environmentChecked = ' and environment'
    } else {
        Write-Warning 'Skipping the MSYS2 compiler environment check: run on Windows with CAGE_MSYS2_ROOT set.'
    }
    # Issue #1714: the SDK host may run even though Windows rejects csc.exe.
    $cet = Get-CSharpCompilerPreflightError 'C:\SDK path\csc.exe' (-2146233082) "Fatal error.`nYour Windows doesn't fully support CET."
    if ($cet -notlike '*csc.exe -version*Windows updates*support CET*') {
        throw 'The CET failure must include the failing launcher, Windows update guidance and original error.'
    }
    $other = Get-CSharpCompilerPreflightError 'csc.exe' 1 'Missing runtime'
    if ($other -notlike '*exit code 1*Missing runtime*' -or $other -like '*Windows updates*') {
        throw 'Other compiler failures must preserve the original error without CET advice.'
    }
    # Issue #1525: the selected Node must copy licenses under a non-ASCII path before QEMU.
    $crash = Get-NodeCopyPreflightError 'C:\node\node.exe' 'v24.14.0' (-1073740791) 'D:\源码\licenses'
    if ($crash -notlike '*v24.14.0*0xC0000409*fs.cpSync*Node.js 24*' -or (Get-NodeCopyPreflightError 'node' 'v24.23.0' 0 'x')) {
        throw 'The Node copy preflight must name the version and crash status and suggest a supported Node.'
    }
    $node = Get-BuildCommand @('node.exe', 'node') -Optional
    if ($node) {
        $copyProbe = Join-Path $root '中文 路径/licenses'
        Assert-NodeFileCopy $node (Split-Path $PSScriptRoot -Parent) $copyProbe
        if (-not (Test-Path -LiteralPath (Join-Path $copyProbe 'exit-country-data') -PathType Container)) {
            throw 'The Node preflight did not exercise the recursive directory copy.'
        }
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
    Write-Output "PASS: QEMU cache locking, rollback, interrupted rebuild recovery, custom output ownership, compiler preflight diagnosis$environmentChecked, Node copy preflight, dependency retry, and GitHub mirror downloads."
} finally { Remove-Item -LiteralPath $root -Recurse -Force }
