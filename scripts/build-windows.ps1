#requires -Version 7.0
[CmdletBinding()]
param(
    [switch]$Release,
    [switch]$Sign,
    [switch]$SkipUI,
    [string]$OutputDirectory,
    [string]$DependencyCache
)
. (Join-Path $PSScriptRoot 'windows-common.ps1')

$repository = Split-Path $PSScriptRoot -Parent
# Renaming a directory requires the same volume. Keep the default staging
# location for CI and stage custom builds next to their destination.
if ($OutputDirectory) {
    $OutputDirectory = [IO.Path]::TrimEndingDirectorySeparator([IO.Path]::GetFullPath($OutputDirectory))
    $stageBase = Split-Path $OutputDirectory -Parent
} else {
    $stageBase = Join-Path $repository '_output'
    $OutputDirectory = Join-Path $stageBase 'windows-amd64/app'
}
if (-not $DependencyCache) { $DependencyCache = Join-Path $repository '_output/windows-deps' }
if (Test-Path -LiteralPath (Join-Path $OutputDirectory 'Uninstall.exe')) { throw 'Do not build over an installed application. Choose a separate output directory and use the installer to upgrade.' }
Assert-NoCageDataInBuildOutput $OutputDirectory
Assert-WindowsWorkbenchTestBase
Assert-WindowsRepositoryLinks $repository
Assert-WindowsInteractiveDesktop
Assert-WindowsBuildDirectoryIntegrity $repository
if (Test-Path -LiteralPath $OutputDirectory) { Assert-WindowsBuildDirectoryIntegrity $OutputDirectory }
$version = Get-CageVersion $repository
$signed = $Release -or $Sign
if ($signed) { Assert-WindowsSigningConfiguration }
$requiredTools = [ordered]@{
    'Go' = @('go')
    '.NET SDK' = @('dotnet')
    'Node.js' = @('node')
    '7-Zip' = @('7z.exe', '7zz', '7z')
}
if (-not $SkipUI) {
    $requiredTools['npm'] = @('npm.cmd', 'npm')
    $requiredTools['uv'] = @('uv')
}
$tools = @{}
$missing = foreach ($name in $requiredTools.Keys) {
    $command = Get-BuildCommand $requiredTools[$name] -Optional
    if ($command) { $tools[$name] = $command } else { $name }
}
if ($missing) { throw "Missing Windows build tools on PATH: $($missing -join ', '). See docs/windows.md#windows-源码构建 for setup instructions." }
$go = $tools['Go']
$dotnet = $tools['.NET SDK']
$node = $tools['Node.js']
$sevenZip = $tools['7-Zip']
Assert-SevenZipFormats $sevenZip
$dependencies = Get-Content -LiteralPath (Join-Path $repository 'packaging/windows/dependencies.json') -Raw | ConvertFrom-Json
$stage = Join-Path $stageBase ("windows-build-" + [guid]::NewGuid().ToString('N'))
$retainStage = $false
$savedGoOS, $savedGoArch, $savedCGO = $env:GOOS, $env:GOARCH, $env:CGO_ENABLED
New-Item -ItemType Directory -Path $stage -Force | Out-Null
Push-Location $repository
try {
    # Collecting licenses copies into this stage near the end of the build.
    Assert-NodeFileCopy $node $repository (Join-Path $stage 'node-copy-check')
    $sdk = (Get-Content -LiteralPath 'global.json' -Raw | ConvertFrom-Json).sdk.version
    try { $actualSdk = (& $dotnet '--version' | Select-Object -Last 1) }
    catch { throw "Install .NET SDK $sdk from global.json before building. $($_.Exception.Message)" }
    if ($actualSdk -ne $sdk) { throw "Expected .NET SDK $sdk from global.json; found $actualSdk." }
    if ($IsWindows) { Assert-WindowsCSharpCompiler $dotnet $sdk }
    foreach ($module in @('.', 'tools/tailnet')) {
        Push-Location $module
        try {
            # Select the module's toolchain before spending time building QEMU.
            Write-Host "Checking Go toolchain for $module"
            Invoke-BuildTool $go @('list', '-m')
        } finally { Pop-Location }
    }
    $qemuBuilt = & (Join-Path $PSScriptRoot 'build-qemu-windows.ps1') -DependencyCache $DependencyCache -UseFingerprintCache
    Get-WindowsCloudKitDependencies $node
    if (-not $SkipUI) {
        Invoke-BuildTool $tools['npm'] @('--prefix', 'ui', 'ci', '--include=dev', '--no-audit', '--no-fund')
        Invoke-BuildTool $tools['npm'] @('run', '--prefix', 'ui', 'build')
    } else {
        Invoke-BuildTool $node @('ui/scripts/verify-build.mjs')
    }
    $limaVersion = (Get-Content 'internal/limaembed/lima-version' -Raw).Trim()
    $assets = Join-Path $repository 'internal/limaembed/assets'
    $guest = Join-Path $assets 'lima-guestagent.Linux-x86_64'
    $env:GOOS = 'linux'; $env:GOARCH = 'amd64'; $env:CGO_ENABLED = '0'
    Invoke-BuildTool $go @('build', '-trimpath', '-ldflags', "-s -w -X github.com/lima-vm/lima/v2/pkg/version.Version=$limaVersion", '-o', $guest, 'github.com/lima-vm/lima/v2/cmd/lima-guestagent')
    $inputStream = [IO.File]::OpenRead($guest)
    $outputStream = [IO.File]::Create("$guest.gz")
    try {
        $gzip = [IO.Compression.GZipStream]::new($outputStream, [IO.Compression.CompressionLevel]::SmallestSize, $true)
        try { $inputStream.CopyTo($gzip) } finally { $gzip.Dispose() }
    } finally { $inputStream.Dispose(); $outputStream.Dispose() }
    Remove-Item -LiteralPath $guest
    New-Item -ItemType Directory -Path (Join-Path $assets 'templates') -Force | Out-Null
    Copy-Item 'third_party/lima/templates/*' (Join-Path $assets 'templates') -Recurse -Force
    $app = Join-Path $stage 'app'
    $resources = Join-Path $app 'resources'
    New-Item -ItemType Directory -Path $resources -Force | Out-Null
    New-Item -ItemType Directory -Path (Join-Path $resources 'runtime') -Force | Out-Null
    $tailnetAssets = Join-Path $repository 'internal/tailnetassets/assets'
    New-Item -ItemType Directory -Path $tailnetAssets -Force | Out-Null
    foreach ($tailnetArch in @('amd64','arm64')) {
        $env:GOOS = 'linux'; $env:GOARCH = $tailnetArch; $env:CGO_ENABLED = '0'
        $tailnetOutput = Join-Path $stage ('cage-tailnet-linux-'+$tailnetArch)
        Push-Location (Join-Path $repository 'tools/tailnet')
        try { Invoke-BuildTool $go @('build','-trimpath','-ldflags','-s -w','-o',$tailnetOutput,'.') } finally { Pop-Location }
        $source = [IO.File]::OpenRead($tailnetOutput)
        $target = [IO.File]::Create((Join-Path $tailnetAssets ('cage-tailnet-linux-'+$tailnetArch+'.gz')))
        try { $compressed = [IO.Compression.GZipStream]::new($target,[IO.Compression.CompressionMode]::Compress); try { $source.CopyTo($compressed) } finally { $compressed.Dispose() } } finally { $source.Dispose(); $target.Dispose() }
    }
    $env:GOARCH = 'amd64'
    $env:GOOS = 'windows'
    $tags = 'external_hcs,external_wsl2,yq_noxml,yq_nolua,yq_noini,yq_nohcl,yq_notoml,yq_noprops,yq_nocsv,yq_nouri,yq_nobase64,yq_nosh,yq_noshell'
    $ldflags = "-s -w -X github.com/Lee-xeo/Claude-Cage/internal/version.Version=$version -X github.com/lima-vm/lima/v2/pkg/version.Version=$limaVersion"
    Invoke-BuildTool $go @('build', '-trimpath', '-tags', $tags, '-ldflags', $ldflags, '-o', (Join-Path $resources 'cage.exe'), './cmd/cage')
    $savedVerifyTemp = $env:TEMP; $savedVerifyTmp = $env:TMP
    try {
        if ($env:CAGE_TEMP) {
            $verifyTemp = [IO.Path]::GetFullPath($env:CAGE_TEMP)
            New-Item -ItemType Directory -Path $verifyTemp -Force | Out-Null
            $env:TEMP = $verifyTemp; $env:TMP = $verifyTemp
        }
        Invoke-BuildTool (Join-Path $resources 'cage.exe') @('verify-vm-assets')
        Invoke-BuildTool (Join-Path $resources 'cage.exe') @('verify-web-assets')
    } finally {
        $env:TEMP = $savedVerifyTemp; $env:TMP = $savedVerifyTmp
    }
    Invoke-BuildTool $dotnet @('publish', 'desktop/windows/Cage.Windows.csproj', '-c', 'Release', '-r', 'win-x64', '--self-contained', 'true',
        '-p:EnableWindowsTargeting=true', '-p:PublishSingleFile=true', '-p:RestoreLockedMode=true', "-p:Version=$version", "-p:InformationalVersion=$version", '-o', $app)
    Get-ChildItem -LiteralPath $app -File | Where-Object { $_.Extension -in @('.pdb', '.xml') } | Remove-Item -Force
    Invoke-BuildTool $node @('scripts/bundle-cloud-kit.mjs', $resources)
    $coreArchive = Get-VerifiedDependency $dependencies.mihomo $DependencyCache
    $core = Join-Path $stage 'mihomo'
    Expand-BuildArchive $coreArchive $core $sevenZip
    $coreExe = @(Get-ChildItem -LiteralPath $core -Filter '*.exe' -Recurse)
    if ($coreExe.Count -ne 1) { throw 'Unexpected Mihomo archive layout.' }
    Copy-Item -LiteralPath $coreExe[0].FullName -Destination (Join-Path $resources 'mihomo.exe')
    $sshArchive = Get-VerifiedDependency $dependencies.openssh $DependencyCache
    $ssh = Join-Path $stage 'openssh'
    Expand-BuildArchive $sshArchive $ssh $sevenZip
    $sshTarget = Join-Path $resources 'runtime/openssh'
    Copy-Item -LiteralPath (Join-Path $ssh 'OpenSSH-Win64') -Destination $sshTarget -Recurse
    # No SSH service is installed. Only the client is used by Cage/Lima.
    foreach ($serverFile in @('sshd.exe', 'sshd-session.exe', 'sshd-auth.exe', 'install-sshd.ps1', 'uninstall-sshd.ps1')) {
        Remove-Item -LiteralPath (Join-Path $sshTarget $serverFile) -Force -ErrorAction SilentlyContinue
    }
    # Windows 10's inbox conhost drops fullscreen mouse tracking. The DLL
    # hosts OpenConsole.exe only when that executable sits beside it. A
    # missing or unsigned file fails the build. At runtime, Windows 10
    # fails the terminal instead of falling back to the inbox host.
    $conptyArchive = Get-VerifiedDependency $dependencies.conpty $DependencyCache
    $conptyStage = Join-Path $stage 'conpty'
    Expand-BuildArchive $conptyArchive $conptyStage $sevenZip
    $conptyDLL = Join-Path $conptyStage 'runtimes/win-x64/native/conpty.dll'
    $conptyConsole = Join-Path $conptyStage 'build/native/runtimes/x64/OpenConsole.exe'
    foreach ($file in @($conptyDLL, $conptyConsole)) {
        if (-not (Test-Path -LiteralPath $file -PathType Leaf)) { throw "ConPTY archive lacks $file" }
        $signature = Get-AuthenticodeSignature -LiteralPath $file
        if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notmatch 'O=Microsoft Corporation') {
            throw "ConPTY file is not signed by Microsoft: $file ($($signature.Status))"
        }
    }
    $conptyTarget = Join-Path $resources 'runtime/conpty'
    New-Item -ItemType Directory -Path $conptyTarget -Force | Out-Null
    Copy-Item -LiteralPath $conptyDLL -Destination (Join-Path $conptyTarget 'conpty.dll')
    Copy-Item -LiteralPath $conptyConsole -Destination (Join-Path $conptyTarget 'OpenConsole.exe')
    $conptyNotices = Join-Path $resources 'licenses/conpty'
    New-Item -ItemType Directory -Path $conptyNotices -Force | Out-Null
    Copy-Item -LiteralPath (Join-Path $repository 'packaging/windows/conpty-license.txt') -Destination (Join-Path $conptyNotices 'LICENSE')
    [IO.File]::WriteAllText((Join-Path $conptyNotices 'NOTICE'), "Microsoft Windows Console ConPTY $($dependencies.conpty.version), unmodified separate binaries.`nSource: $($dependencies.conpty.source)`nLicense: MIT. The text is the Windows Terminal LICENSE.`nOpenConsole.exe is installed beside conpty.dll. Windows 10 requires this pair and fails the terminal if it is missing or cannot be loaded; it does not fall back to the inbox console host. Windows 11 and later keep the system host. macOS and Linux do not ship these binaries because those hosts use a POSIX PTY.`n")
    $qemuArchive = Get-VerifiedDependency $dependencies.qemu $DependencyCache
    $qemuTarget = [IO.Path]::GetFullPath((Join-Path $resources 'runtime/qemu'))
    Expand-BuildArchive $qemuArchive $qemuTarget $sevenZip
    $runtimeManifest = Get-Content (Join-Path $qemuBuilt 'cage-build.json') -Raw | ConvertFrom-Json
    $ownedRuntime = @($runtimeManifest.files | ForEach-Object { $_.name }) + @('cage-build.json')
    foreach ($name in $ownedRuntime) {
        if ([IO.Path]::GetFileName($name) -ne $name) { throw 'Invalid QEMU runtime manifest path.' }
        Copy-Item -LiteralPath (Join-Path $qemuBuilt $name) -Destination $qemuTarget -Force
    }
    # The two executables above are linked against the built dependency closure.
    # Vendor DLLs/executables outside that closure have no runtime consumer.
    Get-ChildItem -LiteralPath $qemuTarget -File -Recurse | Where-Object {
        $_.Extension -in @('.exe', '.dll') -and ($_.DirectoryName -ne $qemuTarget -or $_.Name -notin $ownedRuntime)
    } | Remove-Item -Force
    # Ship the x64 VM only, with its original firmware and notices.
    Get-ChildItem -LiteralPath (Join-Path $qemuTarget 'share') -File |
        Where-Object { $_.Name -match '^edk2-(?:aarch64|arm|loongarch64|riscv)-.*\.fd$' } | Remove-Item -Force
    foreach ($file in @('qemu-system-x86_64.exe', 'qemu-img.exe', 'share/efi-virtio.rom', 'share/kvmvapic.bin')) {
        if (-not (Test-Path -LiteralPath (Join-Path $qemuTarget $file))) { throw "QEMU archive lacks $file" }
    }
    Remove-Item -LiteralPath (Join-Path $qemuTarget '$PLUGINSDIR') -Recurse -Force -ErrorAction SilentlyContinue
    Remove-Item -LiteralPath (Join-Path $qemuTarget 'qemu-uninstall.exe') -Force -ErrorAction SilentlyContinue
    $webviewArchive = Get-VerifiedDependency $dependencies.webview2 $DependencyCache
    Copy-Item -LiteralPath $webviewArchive -Destination (Join-Path $resources 'runtime/MicrosoftEdgeWebView2RuntimeInstallerX64.exe')
    Invoke-BuildTool $node @('scripts/collect-app-licenses.mjs', (Join-Path $resources 'licenses'))
    $coreSourceArchive = Get-VerifiedDependency $dependencies.mihomoSource $DependencyCache
    $coreSource = Join-Path $stage 'mihomo-source'
    Expand-BuildArchive $coreSourceArchive $coreSource $sevenZip
    $coreTar = @(Get-ChildItem -LiteralPath $coreSource -Filter '*.tar')
    if ($coreTar.Count -ne 1) { throw 'Unexpected Mihomo source archive layout.' }
    Expand-BuildArchive $coreTar[0].FullName $coreSource $sevenZip
    $coreLicense = Join-Path $coreSource ("mihomo-" + $dependencies.mihomo.version.TrimStart('v') + '/LICENSE')
    if (-not (Test-Path -LiteralPath $coreLicense -PathType Leaf)) { throw 'Mihomo source license is missing.' }
    $coreNotices = Join-Path $resources 'licenses/mihomo'
    New-Item -ItemType Directory -Path $coreNotices -Force | Out-Null
    Copy-Item -LiteralPath $coreLicense -Destination (Join-Path $coreNotices 'LICENSE')
    [IO.File]::WriteAllText((Join-Path $coreNotices 'NOTICE'), "Mihomo $($dependencies.mihomo.version), unmodified separate executable.`nSource: $($dependencies.mihomo.source)`nLicense: GPL-3.0; corresponding source accompanies the installer.`n")
    # Runtime packs and WebView2 are absent from the frontend license collector.
    $resolvedAssets = Get-Content -LiteralPath 'desktop/windows/obj/project.assets.json' -Raw | ConvertFrom-Json
    $nuget = @($resolvedAssets.packageFolders.PSObject.Properties.Name)[0]
    $runtimeVersion = $dependencies.dotnet.runtimeVersion
    $runtimePacks = @($resolvedAssets.project.frameworks.PSObject.Properties.Value.downloadDependencies |
        Where-Object { $_.name -in @('Microsoft.NETCore.App.Runtime.win-x64', 'Microsoft.WindowsDesktop.App.Runtime.win-x64') })
    if ($runtimePacks.Count -ne 2 -or @($runtimePacks | Where-Object { $_.version -ne "[$runtimeVersion, $runtimeVersion]" }).Count -ne 0) {
        throw "Resolved .NET runtime differs from the pinned $runtimeVersion in packaging/windows/dependencies.json. Use SDK $sdk from global.json."
    }
    $webviewVersion = ((Get-Content -LiteralPath 'desktop/windows/packages.lock.json' -Raw | ConvertFrom-Json).dependencies.PSObject.Properties.Value |
        ForEach-Object { $_.PSObject.Properties } | Where-Object { $_.Name -eq 'Microsoft.Web.WebView2' } | Select-Object -First 1).Value.resolved
    foreach ($package in @("microsoft.netcore.app.runtime.win-x64/$runtimeVersion", "microsoft.windowsdesktop.app.runtime.win-x64/$runtimeVersion", "microsoft.web.webview2/$webviewVersion")) {
        $source = Join-Path $nuget $package
        $target = Join-Path $resources "licenses/nuget/$package"
        New-Item -ItemType Directory -Path $target -Force | Out-Null
        $notices = @(Get-ChildItem -LiteralPath $source -File | Where-Object { $_.Name -match '^(LICENSE|NOTICE|THIRD.?PARTY)' })
        if ($notices.Count -eq 0) { throw "Missing runtime license: $package" }
        $notices | Copy-Item -Destination $target
    }
    Copy-Item -LiteralPath 'packaging/windows/dependencies.json' -Destination (Join-Path $resources 'dependencies.json')
    Copy-Item -LiteralPath 'packaging/windows/README.txt' -Destination (Join-Path $app 'README.txt')
    Copy-Item -LiteralPath 'LICENSE' -Destination (Join-Path $app 'LICENSE.txt')
    [IO.File]::WriteAllText((Join-Path $app 'Cage.install-id'), 'io.github.lee-xeo.claude-cage')
    [IO.File]::WriteAllText((Join-Path $app 'version.txt'), $version)
    if ($signed) {
        $signTool = Get-SigningTool
        foreach ($file in @('Cage.exe', 'resources/cage.exe', 'resources/mihomo.exe')) { Sign-CageFile (Join-Path $app $file) $signTool }
        foreach ($file in (Get-WindowsQemuBinaries $qemuTarget)) {
            Sign-CageFile $file.FullName $signTool
            Assert-CageReleaseSignature $file.FullName
        }
        # Preserve the original unsigned build identity for corresponding
        # sources. The shipped manifest hashes the final Authenticode files.
        $runtimeManifest | Add-Member -NotePropertyName unsignedManifestSha256 -NotePropertyValue (
            (Get-FileHash -LiteralPath (Join-Path $qemuBuilt 'cage-build.json') -Algorithm SHA256).Hash)
        foreach ($file in $runtimeManifest.files) {
            $file.sha256 = (Get-FileHash -LiteralPath (Join-Path $qemuTarget $file.name) -Algorithm SHA256).Hash
        }
        $runtimeManifest | ConvertTo-Json -Depth 4 | Set-Content -LiteralPath (Join-Path $qemuTarget 'cage-build.json') -Encoding utf8
    } else {
        [IO.File]::WriteAllText((Join-Path $app 'DEVELOPMENT-BUILD.txt'), "Unsigned development build. Automatic update installation is disabled. Windows 10/11 runtime acceptance is still required.`n")
    }
    Assert-WindowsQemuRuntime $qemuTarget -Firmware
    try { Assert-WindowsWorkbench $app }
    catch {
        $retainStage = $true
        Write-Warning "Workbench acceptance failed. Build candidate retained at $app"
        throw
    }
    Publish-WindowsBuild -Candidate $app -OutputDirectory $OutputDirectory
    Write-Host "Built Windows x64 application: $OutputDirectory"
} finally {
    Pop-Location
    $env:GOOS = $savedGoOS; $env:GOARCH = $savedGoArch; $env:CGO_ENABLED = $savedCGO
    if (-not $retainStage -and (Test-Path -LiteralPath $stage)) {
        try { Remove-Item -LiteralPath $stage -Recurse -Force -ErrorAction Stop }
        catch { Write-Warning "Temporary build files remain at $stage. Cleanup did not complete: $($_.Exception.Message)" }
    }
}
