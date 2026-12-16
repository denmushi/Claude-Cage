#requires -Version 7.0
# Run the Windows dependency prefetch entry point with local pins and no network.
$ErrorActionPreference = 'Stop'
if (-not $IsWindows) { Write-Host 'Skipping Windows TLS fallback on this host.'; return }
$root = Join-Path ([IO.Path]::GetTempPath()) ('cloud-download-' + [guid]::NewGuid().ToString('N'))
$scripts = Join-Path $root 'scripts'
$cache = Join-Path $root 'windows-cache'
$previous = @{}
try {
    foreach ($name in @('CAGE_CLOUD_KIT', 'CAGE_CLOUD_KIT_ARM64', 'CAGE_CLOUD_KIT_ARCHES', 'CAGE_GITHUB_MIRROR')) {
        $previous[$name] = [Environment]::GetEnvironmentVariable($name)
        [Environment]::SetEnvironmentVariable($name, $null)
    }
    $env:CAGE_CLOUD_KIT_ARCHES = 'all'
    $env:CAGE_CLOUD_KIT_ARM64 = 'offline.tar'
    foreach ($path in @($scripts, $cache, "$root/packaging/windows")) { [IO.Directory]::CreateDirectory($path) | Out-Null }
    foreach ($name in @('fetch-windows-dependencies.ps1', 'windows-common.ps1', 'bundle-cloud-kit.mjs', 'proxy-core.mjs', 'is-main-module.mjs')) {
        Copy-Item -LiteralPath (Join-Path $PSScriptRoot $name) -Destination $scripts
    }
    [IO.File]::WriteAllText("$scripts/fetch-build-artifact.mjs", @'
export function sha256() { throw Error("unexpected digest call"); }
export function fetchBuildArtifact() { throw Error("curl exit 35, CRYPT_E_REVOCATION_OFFLINE"); }
if (process.argv[1].endsWith("fetch-build-artifact.mjs")) process.exitCode = 35;
'@)
    [IO.File]::WriteAllText("$cache/local", 'verified')
    $hash = (Get-FileHash -LiteralPath "$cache/local").Hash.ToLowerInvariant()
    $manifest = @{ qemuPythonWheels = @() }
    foreach ($name in @('mihomo', 'mihomoSource', 'openssh', 'conpty', 'qemu', 'webview2', 'qemuKeycodemap')) {
        $manifest[$name] = @{ url = 'https://example.invalid/local'; file = 'local'; hash = $hash; algorithm = 'SHA256' }
    }
    $manifest | ConvertTo-Json | Set-Content "$root/packaging/windows/dependencies.json"
    $pin = Get-Content (Join-Path $PSScriptRoot '../packaging/proxy-core.json') -Raw | ConvertFrom-Json
    $pin.assets.'linux-amd64'.sha256 = $hash
    $pin | ConvertTo-Json -Depth 8 | Set-Content "$root/packaging/proxy-core.json"
    function Invoke-WebRequest {
        param($Uri, $OutFile, $TimeoutSec, $MaximumRedirection)
        if ($Uri -notlike 'https://github.com/*/mihomo-linux-amd64-*') { throw "Unexpected URL: $Uri" }
        [IO.File]::WriteAllText($OutFile, $fixtureBytes)
    }
    $fixtureBytes = 'verified'
    & "$scripts/fetch-windows-dependencies.ps1" -DependencyCache $cache
    $file = Join-Path "$root/_output/linux-deps" ($pin.assets.'linux-amd64'.file.Replace('{version}', $pin.version))
    if ([IO.File]::ReadAllText($file) -ne 'verified') { throw 'Missing cloud dependency.' }
    [IO.File]::Delete($file)
    $fixtureBytes = 'wrong bytes'
    try {
        & "$scripts/fetch-windows-dependencies.ps1" -DependencyCache $cache
        throw 'Corrupt fallback download accepted.'
    } catch {
        if ($_.Exception.Message -notlike '*checksum mismatch*') { throw }
    }
    if (Test-Path -LiteralPath $file) { throw 'Corrupt fallback download was cached.' }
    Write-Host 'Verified Windows cloud dependency fallback, offline kit exclusion and checksum rejection.'
} finally {
    foreach ($name in $previous.Keys) { [Environment]::SetEnvironmentVariable($name, $previous[$name]) }
    Remove-Item -LiteralPath $root -Recurse -Force
}
