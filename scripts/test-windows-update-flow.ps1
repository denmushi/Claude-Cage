#requires -Version 7.0
# Runs real updater/helper/NSIS transactions on an elevated disposable runner.
# Release transport and workbench acknowledgement use headless local fixtures.
# WebView2 must already be installed by the owning CI job.
[CmdletBinding()]
param([switch]$DisposableMachine)
$ErrorActionPreference = 'Stop'
if (!$IsWindows) { throw 'Complete updater transactions require Windows.' }
if ($env:GITHUB_ACTIONS -ne 'true' -and !$DisposableMachine) { throw 'Use -DisposableMachine only on an isolated Windows test machine.' }
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
try { $administrator = [Security.Principal.WindowsPrincipal]::new($identity).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator) }
finally { $identity.Dispose() }
if (!$administrator) { throw 'Use an elevated disposable Windows runner for temporary test certificate trust.' }
$repository = Split-Path $PSScriptRoot -Parent
$registration = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\ClaudeCage'
if (Test-Path $registration) { throw 'Use a test account without an installed Cage application.' }
$root = Join-Path ([IO.Path]::GetTempPath()) ('cage-update-flow-' + [guid]::NewGuid().ToString('N'))
$reportBase = if ($env:RUNNER_TEMP) { $env:RUNNER_TEMP } else { [IO.Path]::GetTempPath() }
$reportPath = Join-Path $reportBase ('cage-smoke-update-' + [guid]::NewGuid().ToString('N') + '.json')
$certificate = $null
$passed = $false
$results = @()
function Check([bool]$Value, [string]$Message) { if (!$Value) { throw $Message } }
function Write-Text([string]$Path, [string]$Value) {
    [IO.Directory]::CreateDirectory((Split-Path $Path -Parent)) | Out-Null
    [IO.File]::WriteAllText($Path, $Value)
}
function Wait-File([string]$Path) {
    $deadline = [DateTime]::UtcNow.AddMinutes(3)
    while ($true) {
        if ((Split-Path $Path -Leaf) -ne 'parent-failed.json' -and (Test-Path -LiteralPath (Join-Path $profile 'parent-failed.json'))) {
            $failure = Get-Content -LiteralPath (Join-Path $profile 'parent-failed.json') -Raw | ConvertFrom-Json
            throw "Native updater rejected the fixture: $($failure.message)"
        }
        if (Test-Path -LiteralPath $Path) {
            try {
                $value = Get-Content -LiteralPath $Path -Raw | ConvertFrom-Json
                if ($null -ne $value) { return $value }
            } catch [IO.IOException] { } catch [ArgumentException] { }
        }
        if ([DateTime]::UtcNow -ge $deadline) { throw "Update transaction timed out waiting for $Path" }
        Start-Sleep -Milliseconds 100
    }
}
function Run-Tool([string]$File, [string[]]$Arguments) {
    & $File @Arguments | Out-Host
    if ($LASTEXITCODE -ne 0) { throw "$File failed with exit $LASTEXITCODE" }
}
function Sign([string]$Path) {
    $signature = Set-AuthenticodeSignature -LiteralPath $Path -Certificate $certificate -HashAlgorithm SHA256
    Check ($signature.Status -eq 'Valid') "Fixture signature was not trusted: $Path ($($signature.Status))"
}
function Start-Fixture([string]$Executable, [string]$Profile, [string[]]$Arguments) {
    $start = [Diagnostics.ProcessStartInfo]::new($Executable)
    $start.UseShellExecute = $false
    $start.WorkingDirectory = $root
    # Test relative-to-absolute profile inheritance through the real launcher.
    $start.Environment['CLAUDE_CAGE_CONFIG'] = [IO.Path]::GetRelativePath($root, (Join-Path $Profile 'config.json'))
    foreach ($argument in $Arguments) { $start.ArgumentList.Add($argument) }
    return [Diagnostics.Process]::Start($start)
}
function Open-RegistrationKey([System.Security.AccessControl.RegistryRights]$Rights, [switch]$Writable) {
    # SetAccessControl rejects a key opened without ReadWriteSubTree, even when
    # the access mask includes ChangePermissions. Do not also request SetValue:
    # the deny rule below must still leave this handle open for unlock.
    $check = if ($Writable) { [Microsoft.Win32.RegistryKeyPermissionCheck]::ReadWriteSubTree } else { [Microsoft.Win32.RegistryKeyPermissionCheck]::ReadSubTree }
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey(
        'Software\Microsoft\Windows\CurrentVersion\Uninstall\ClaudeCage', $check, $Rights)
    if ($null -eq $key) { throw 'The fixture uninstall key is missing.' }
    return $key
}
function Lock-RegistrationValues {
    $rights = [System.Security.AccessControl.RegistryRights]::ReadPermissions -bor [System.Security.AccessControl.RegistryRights]::ChangePermissions
    $key = Open-RegistrationKey $rights -Writable
    try {
        $acl = $key.GetAccessControl()
        $rule = [System.Security.AccessControl.RegistryAccessRule]::new(
            [System.Security.Principal.WindowsIdentity]::GetCurrent().User,
            [System.Security.AccessControl.RegistryRights]::SetValue,
            [System.Security.AccessControl.InheritanceFlags]::None,
            [System.Security.AccessControl.PropagationFlags]::None,
            [System.Security.AccessControl.AccessControlType]::Deny)
        $acl.AddAccessRule($rule)
        $key.SetAccessControl($acl)
    } finally { $key.Dispose() }
}
function Unlock-RegistrationValues {
    if (!(Test-Path -LiteralPath $registration)) { return }
    $rights = [System.Security.AccessControl.RegistryRights]::ReadPermissions -bor [System.Security.AccessControl.RegistryRights]::ChangePermissions
    $key = Open-RegistrationKey $rights -Writable
    try {
        $acl = $key.GetAccessControl()
        $user = [System.Security.Principal.WindowsIdentity]::GetCurrent().User
        foreach ($rule in @($acl.GetAccessRules($true, $false, [System.Security.Principal.SecurityIdentifier]))) {
            if ($rule.AccessControlType -eq 'Deny' -and $rule.IdentityReference -eq $user) {
                [void]$acl.RemoveAccessRule($rule)
            }
        }
        $key.SetAccessControl($acl)
    } finally { $key.Dispose() }
}
function Run-Uninstaller([string]$Uninstaller) {
    $start = [Diagnostics.ProcessStartInfo]::new($Uninstaller)
    $start.UseShellExecute = $false
    $start.Arguments = '/S'
    $process = [Diagnostics.Process]::Start($start)
    try {
        Check ($process.WaitForExit(120000)) 'Uninstall timed out.'
        Check ($process.ExitCode -eq 0) "Uninstall exited $($process.ExitCode)."
    } finally { $process.Dispose() }
}
function Assert-PreservedData([hashtable]$Personal, [string]$Profile, [string]$Target) {
    Check ((Get-Content -LiteralPath (Join-Path $Target 'my-project/work.txt') -Raw) -eq 'original project') 'Update, reinstall, or uninstall lost the project file.'
    Check ((Get-Content -LiteralPath (Join-Path $Target 'CageData/state/persistent.img') -Raw) -eq 'existing-disk') 'Persistent data in the installation directory changed.'
    Check ((Get-Item -LiteralPath (Join-Path $Target 'linked-project')).LinkType -eq 'Junction') 'The project junction was replaced.'
    Check ((Get-Content -LiteralPath (Join-Path $Target 'linked-project/file.txt') -Raw) -eq 'outside-project') 'The project junction target changed.'
    foreach ($entry in $Personal.GetEnumerator()) {
        Check ((Get-Content -LiteralPath (Join-Path $Profile $entry.Key) -Raw) -eq $entry.Value) "Personal data changed: $($entry.Key)"
    }
}
function Wait-InstallationIdle {
    # NSIS may still hold Global\Cage.Installation after the launching process
    # has exited, while its copied uninstaller finishes.
    $deadline = [DateTime]::UtcNow.AddSeconds(60)
    do {
        $mutex = $null
        try {
            $mutex = [Threading.Mutex]::OpenExisting('Global\Cage.Installation')
        } catch [Threading.WaitHandleCannotBeOpenedException] {
            return
        } finally {
            if ($mutex) { $mutex.Dispose() }
        }
        Start-Sleep -Milliseconds 200
    } while ([DateTime]::UtcNow -lt $deadline)
    throw 'The installation lock was still held.'
}
function Run-LegacyUpdate([string]$Installer, [string]$Target, [string]$Diagnostic) {
    Wait-InstallationIdle
    # An already installed helper only sends /S /UPDATE. It does not pass the
    # registration switch, and it treats every non-zero installer exit as rollback.
    $start = [Diagnostics.ProcessStartInfo]::new($Installer)
    $start.UseShellExecute = $false
    $start.WorkingDirectory = $root
    $start.Arguments = '/S /UPDATE /DIAGNOSTICS="' + $Diagnostic + '" /D=' + $Target
    $process = [Diagnostics.Process]::Start($start)
    try {
        Check ($process.WaitForExit(180000)) 'The legacy update installer timed out.'
        Check ($process.ExitCode -eq 0) "An older helper would roll back exit $($process.ExitCode)."
    } finally { $process.Dispose() }
}
function Run-Installer([string]$Installer, [string]$Target, [string]$Diagnostic) {
    Wait-InstallationIdle
    $start = [Diagnostics.ProcessStartInfo]::new($Installer)
    $start.UseShellExecute = $false
    $start.WorkingDirectory = $root
    $start.Arguments = '/S /DESKTOPSHORTCUT=0 /STARTMENUSHORTCUT=0 /DIAGNOSTICS="' + $Diagnostic + '" /D=' + $Target
    $process = [Diagnostics.Process]::Start($start)
    try {
        Check ($process.WaitForExit(180000)) 'The fixture installer timed out.'
        Check ($process.ExitCode -eq 0) "The fixture installer exited $($process.ExitCode)."
    } finally { $process.Dispose() }
}
function Read-InstallerDiagnostic([string]$Path) {
    try {
        $file = Get-Item -LiteralPath $Path -ErrorAction SilentlyContinue
        if ($file -and !$file.PSIsContainer -and $file.Length -le 8192) {
            return Get-Content -LiteralPath $Path -Raw | ConvertFrom-Json
        }
    } catch {
        Write-Warning "Could not read installer diagnostic: $(Split-Path $Path -Leaf)"
    }
}
function Build-Package([string]$Version) {
    $directory = Join-Path $root $Version
    $app = Join-Path $directory 'app'
    Run-Tool 'dotnet' @('publish', (Join-Path $repository 'desktop/windows.update-tests/UpdateFlow.csproj'), '-c', 'Release', '-r', 'win-x64',
        '--self-contained', 'true', '-p:PublishSingleFile=true', '-p:IncludeNativeLibrariesForSelfExtract=true',
        "-p:Version=$Version", "-p:InformationalVersion=$Version", '-o', $app)
    Sign (Join-Path $app 'Cage.exe')
    [IO.Directory]::CreateDirectory((Join-Path $app 'resources')) | Out-Null
    Copy-Item -LiteralPath (Join-Path $app 'Cage.exe') -Destination (Join-Path $app 'resources/cage.exe')
    Write-Text (Join-Path $app 'Cage.install-id') 'io.github.lee-xeo.claude-cage'
    Write-Text (Join-Path $app 'version.txt') $Version
    Write-Text (Join-Path $app 'LICENSE.txt') 'Isolated updater transaction fixture; not a Cage distribution.'
    $files = @(Get-ChildItem -LiteralPath $app -File -Recurse | ForEach-Object {
        @{path = [IO.Path]::GetRelativePath($app, $_.FullName).Replace('\','/'); sha256 = (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash.ToLowerInvariant()}
    })
    @{version = 1; files = $files} | ConvertTo-Json -Depth 4 | Set-Content -LiteralPath (Join-Path $app 'Cage.install-files.json')
    $setup = Join-Path $directory 'setup.exe'
    $compiler = (Get-Command makensis.exe -ErrorAction Stop).Source
    Run-Tool $compiler @('/V2', '/INPUTCHARSET', 'UTF8', "/DAPP_DIR=$app", "/DVERSION=$Version", "/DVERSION_NUMERIC=$Version.0",
        "/DFILE_MANIFEST=$app\Cage.install-files.json", "/DOUTPUT_FILE=$setup", (Join-Path $repository 'packaging/windows/Cage.nsi'))
    Sign $setup
    return @{setup = $setup; app = $app}
}

try {
    [IO.Directory]::CreateDirectory($root) | Out-Null
    Write-Host 'Creating a temporary test signing certificate.'
    $certificate = New-SelfSignedCertificate -Type CodeSigningCert -Subject ('CN=Updater transaction ' + [guid]::NewGuid().ToString('N')) -CertStoreLocation Cert:\CurrentUser\My
    $publicCertificate = [Security.Cryptography.X509Certificates.X509Certificate2]::new($certificate.RawData)
    try {
        foreach ($storeName in @('Root','TrustedPublisher')) {
            # CurrentUser Root prompts for interactive confirmation even through
            # X509Store.Add. Only public trust goes into the disposable machine.
            Write-Host "Trusting the temporary signer in LocalMachine/$storeName."
            $store = [Security.Cryptography.X509Certificates.X509Store]::new($storeName, 'LocalMachine')
            try { $store.Open('ReadWrite'); $store.Add($publicCertificate) } finally { $store.Dispose() }
        }
    } finally { $publicCertificate.Dispose() }
    Write-Host 'Building signed old and new fixture packages.'
    $old = Build-Package '0.1.7'
    $new = Build-Package '0.1.8'
    foreach ($mode in @('success','cli-success','cli-active','installer-failure','startup-failure','signature-failure','digest-failure','registration-incomplete','legacy-registration')) {
        $success = $mode -in @('success','cli-success','registration-incomplete','legacy-registration')
        $lockedRegistration = $false
        Write-Host "Running Windows update transaction: $mode"
        $scenario = Join-Path $root $mode
        $target = Join-Path $scenario 'installed application'
        $profile = Join-Path $scenario 'selected profile'
        $installer = $new.setup
        if ($mode -eq 'signature-failure') {
            [IO.Directory]::CreateDirectory($scenario) | Out-Null
            $installer = Join-Path $scenario 'tampered-setup.exe'
            $bytes = [IO.File]::ReadAllBytes($new.setup)
            $bytes[1024] = $bytes[1024] -bxor 1
            [IO.File]::WriteAllBytes($installer, $bytes)
        }
        $initialDiagnostic = Join-Path $profile 'initial-installer.json'
        $updateDiagnostic = Join-Path $profile 'update-installer.json'
        $holder = $null; $parent = $null; $helper = $null; $disk = $null
        try {
            Write-Text (Join-Path $profile 'fixture.json') (@{mode = $mode; installer = $installer} | ConvertTo-Json)
            Run-Installer $old.setup $target $initialDiagnostic
            Check ((Read-InstallerDiagnostic $initialDiagnostic).status -eq 'success') 'The initial installer did not record success.'
            $originalHash = (Get-FileHash -LiteralPath (Join-Path $target 'Cage.exe')).Hash
            $personal = @{
                'account.json' = 'existing-account'; 'favorites.json' = 'existing-favorites';
                'credentials/private.txt' = 'existing-login'; 'config.json' = 'existing-config'
            }
            foreach ($entry in $personal.GetEnumerator()) { Write-Text (Join-Path $profile $entry.Key) $entry.Value }
            if ($mode -eq 'success') {
                # A historical installer removed its stage after a failed rollback
                # finalization. The installed updater must recover before handoff.
                $staleStage = Join-Path $scenario 'cancelled-upgrade'
                Copy-Item -LiteralPath $target -Destination $staleStage -Recurse
                $staleReceipt = $target + '.cage-installation.json'
                $fileHelper = Join-Path $repository 'packaging/windows/installation-files.ps1'
                Run-Tool 'powershell.exe' @('-NoProfile','-ExecutionPolicy','Bypass','-File',$fileHelper,'-Operation','prepare','-Source',$target,'-Target',$staleStage,'-Backup',(Join-Path $scenario 'unused-backup'),'-Receipt',$staleReceipt,'-KeepInPlace','CageData')
                $staleHash = (Get-FileHash -LiteralPath $staleReceipt).Hash
                Remove-Item -LiteralPath $staleStage -Recurse -Force
            }
            Write-Text (Join-Path $target 'my-project/work.txt') 'original project'
            Write-Text (Join-Path $target 'CageData/state/persistent.img') 'existing-disk'
            Write-Text (Join-Path $scenario 'outside-project/file.txt') 'outside-project'
            $linkCommand = 'mklink /J "' + (Join-Path $target 'linked-project') + '" "' + (Join-Path $scenario 'outside-project') + '"'
            & cmd.exe /d /c $linkCommand | Out-Null
            Check ($LASTEXITCODE -eq 0) 'Could not create the isolated project junction.'
            if ($success) {
                # A registered VM can keep its disk open while the update runs.
                # CageData stays in place, so the open disk must not block it (#108).
                $disk = [IO.File]::Open((Join-Path $target 'CageData/state/persistent.img'), 'Open', 'Read', 'Read')
            }
            if ($mode -in @('registration-incomplete','legacy-registration')) {
                # The uninstall value can still be read. SetValue is denied, which
                # is the update form of a read-only HKCU uninstall key.
                Lock-RegistrationValues
                $lockedRegistration = $true
                $readable = Open-RegistrationKey ([System.Security.AccessControl.RegistryRights]::ReadKey)
                try { Check ($readable.GetValue('InstallLocation') -eq $target) 'The read-only uninstall key hid InstallLocation.' }
                finally { $readable.Dispose() }
                $writable = $null
                $denied = $false
                try {
                    $writable = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Software\Microsoft\Windows\CurrentVersion\Uninstall\ClaudeCage', $true)
                    if ($null -eq $writable) { throw 'The uninstall key disappeared.' }
                    $writable.SetValue('CageRegistrationProbe', 1, [Microsoft.Win32.RegistryValueKind]::DWord)
                } catch [System.UnauthorizedAccessException] {
                    $denied = $true
                } catch [System.Security.SecurityException] {
                    # RegOpenKeyEx maps a denied SetValue to "Requested registry access is not allowed."
                    $denied = $true
                } finally {
                    if ($writable) { $writable.Dispose() }
                }
                Check $denied 'The uninstall key still accepted a value write.'
            }
            if ($mode -eq 'legacy-registration') {
                Run-LegacyUpdate $new.setup $target $updateDiagnostic
                $legacyReport = Read-InstallerDiagnostic $updateDiagnostic
                Check ($legacyReport.phase -eq 'registering_installation' -and $legacyReport.status -eq 'failed') 'An older helper did not keep the failed registration diagnostic.'
                Check ($legacyReport.helperExit -like 'install_location*') "Legacy update did not name InstallLocation: $($legacyReport.helperExit)"
                Unlock-RegistrationValues
                $lockedRegistration = $false
                $rejected = $false
            } else {
            if ($mode -eq 'installer-failure') {
                $holder = Start-Fixture (Join-Path $old.app 'Cage.exe') $profile @('--hold-directory', $target)
                $null = Wait-File (Join-Path $profile 'held.json')
            }
            $parent = if ($mode -in @('cli-success','cli-active')) {
                Start-Fixture (Join-Path $target 'resources/cage.exe') $profile @('--drive-cli')
            } else { Start-Fixture (Join-Path $target 'Cage.exe') $profile @('--start-update') }
            $rejected = $mode -in @('signature-failure','digest-failure','cli-active')
            if ($mode -eq 'cli-active') {
                $failure = Wait-File (Join-Path $profile 'parent-failed.json')
                Check ($failure.phase -eq 'failed' -and $failure.message -like '*cage stop*') 'The terminal did not report the active-work prerequisite.'
                Check ($parent.WaitForExit(30000) -and $parent.ExitCode -eq 1) 'The terminal did not finish after the active-work refusal.'
                $probe = Get-Content (Join-Path $profile 'handoff-0.1.7.json') -Raw | ConvertFrom-Json
                Check (!$probe.stop -and !(Test-Path -LiteralPath $updateDiagnostic)) 'The terminal stopped work or launched the installer after refusal.'
            } elseif ($rejected) {
                $failure = Wait-File (Join-Path $profile 'parent-failed.json')
                Check ($failure.phase -eq 'failed') 'An invalid update did not report failure.'
                Check ($parent.WaitForExit(30000) -and $parent.ExitCode -eq 1) 'The fixture did not finish after rejecting an invalid update.'
                Check (!(Test-Path -LiteralPath (Join-Path $profile 'helper.json'))) 'An invalid update started the installer helper.'
                Check (!(Test-Path -LiteralPath (Join-Path $profile 'handoff-0.1.7.json'))) 'An invalid update stopped the original environment.'
            } else {
                $helperInfo = Wait-File (Join-Path $profile 'helper.json')
                Check ($helperInfo.directory.TrimEnd('\') -eq (Join-Path $profile 'updates').TrimEnd('\')) 'The real AppUpdater launched its helper inside the installation directory.'
                try {
                    $helper = [Diagnostics.Process]::GetProcessById($helperInfo.pid)
                    # Pin the live process handle before it exits. PID lookup
                    # alone cannot retain the exit code after Windows reaps it.
                    $null = $helper.SafeHandle
                } catch [ArgumentException] { $helper = $null }
                Check ($parent.WaitForExit(180000)) 'The parent did not hand off installation.'
                Check ($parent.ExitCode -eq 0) 'The real AppUpdater failed before committing the installation.'
                $finished = Wait-File (Join-Path $profile 'helper-finished.json')
                if ($helper) { Check ($helper.WaitForExit(180000)) 'The updater helper did not exit.' }
                $result = Wait-File (Join-Path $profile 'updates/last-result.json')
                Check ([bool]$result.success -eq $success) "Unexpected installation result: $($result.message)"
                $expectedInstallerStatus = if ($mode -in @('installer-failure','registration-incomplete')) { 'failed' } else { 'success' }
                Check ((Read-InstallerDiagnostic $updateDiagnostic).status -eq $expectedInstallerStatus) "The update installer did not record $expectedInstallerStatus."
                Check ($finished.exit -eq $(if ($success) { 0 } else { 1 })) 'The helper result and transaction return value disagreed.'
                if ($helper) { Check ($helper.ExitCode -eq $finished.exit) "The helper process exit ($($helper.ExitCode)) disagreed with the transaction result ($($finished.exit))." }
            }
            }
            if ($success) {
                if ($mode -eq 'success') {
                    $archived = @(Get-ChildItem -LiteralPath $scenario -Filter 'installed application.cage-installation.json.*.bak')
                    Check ($archived.Count -eq 1 -and (Get-FileHash -LiteralPath $archived[0].FullName).Hash -eq $staleHash) 'Automatic update failed to archive the original stranded receipt.'
                }
                if ($mode -ne 'legacy-registration') {
                    $null = Wait-File (Join-Path $profile 'active.json')
                }
                if ($mode -eq 'cli-success') {
                    $handoff = Wait-File (Join-Path $profile 'cli-handoff.json')
                    Check ($handoff.confirmed -and $handoff.waited) 'The installer ran before the confirmed terminal caller released its installed executable.'
                }
                Check ([Diagnostics.FileVersionInfo]::GetVersionInfo((Join-Path $target 'Cage.exe')).ProductVersion -eq '0.1.8') 'The update did not install the requested version.'
            } elseif (!$rejected) {
                $reopened = Wait-File (Join-Path $profile 'reopened.json')
                Check ($reopened.version -eq '0.1.7' -and $reopened.profile -eq $profile) 'The original application did not reopen with its original profile.'
            }
            if (!$success) {
                Check ((Get-FileHash -LiteralPath (Join-Path $target 'Cage.exe')).Hash -eq $originalHash) 'The failed update did not retain the original program bytes.'
            }
            $project = if ($mode -eq 'startup-failure') { 'saved by new version' } else { 'original project' }
            Check ((Get-Content -LiteralPath (Join-Path $target 'my-project/work.txt') -Raw) -eq $project) 'Update or rollback lost the latest project contents.'
            Check ((Get-Content -LiteralPath (Join-Path $target 'CageData/state/persistent.img') -Raw) -eq 'existing-disk') 'Persistent data in the installation directory changed.'
            Check ((Get-Item -LiteralPath (Join-Path $target 'linked-project')).LinkType -eq 'Junction') 'Update or rollback replaced the project junction.'
            Check ((Get-Content -LiteralPath (Join-Path $target 'linked-project/file.txt') -Raw) -eq 'outside-project') 'The project junction target changed.'
            foreach ($entry in $personal.GetEnumerator()) { Check ((Get-Content -LiteralPath (Join-Path $profile $entry.Key) -Raw) -eq $entry.Value) "Personal data changed: $($entry.Key)" }
            if ($mode -eq 'registration-incomplete') {
                $registrationReport = Read-InstallerDiagnostic $updateDiagnostic
                Check ($registrationReport.phase -eq 'registering_installation') 'A read-only uninstall key was reported as a completed update.'
                Check ($registrationReport.helperExit -like 'install_location*') "Registration failure did not name InstallLocation: $($registrationReport.helperExit)"
                Check ($registrationReport.helperExit -notlike '*terminal_path*') "PATH registration failed as well: $($registrationReport.helperExit)"
                Check ($result.message -like '*注册未完成*') 'The updater did not report that registration remained incomplete.'
                if ($disk) { $disk.Dispose(); $disk = $null }
                Write-Text (Join-Path $profile 'release.json') '{}'
                $candidate = Get-Content -LiteralPath (Join-Path $profile 'candidate.json') -Raw | ConvertFrom-Json
                $running = Get-Process -Id $candidate.pid -ErrorAction SilentlyContinue
                if ($running) {
                    try { Check ($running.WaitForExit(30000)) 'The updated fixture kept running after release.' }
                    finally { $running.Dispose() }
                }
                Unlock-RegistrationValues
                $lockedRegistration = $false
                $reinstallDiagnostic = Join-Path $profile 'reinstall-installer.json'
                Run-Installer $new.setup $target $reinstallDiagnostic
                Check ((Read-InstallerDiagnostic $reinstallDiagnostic).status -eq 'success') 'Reinstall after a read-only uninstall key did not record success.'
                Assert-PreservedData $personal $profile $target
                Run-Uninstaller (Join-Path $target 'Uninstall.exe')
                $deadline = [DateTime]::UtcNow.AddSeconds(120)
                while ((Test-Path -LiteralPath (Join-Path $target 'Cage.exe')) -and [DateTime]::UtcNow -lt $deadline) { Start-Sleep -Milliseconds 200 }
                Check (!(Test-Path -LiteralPath (Join-Path $target 'Cage.exe'))) 'Uninstall left the updated program in place.'
                Assert-PreservedData $personal $profile $target
            }
            Check (!(Test-Path -LiteralPath ($target + '.cage-installation.json'))) 'A completed failure left a blocking recovery receipt.'
            if ($mode -ne 'legacy-registration') {
                Check (@(Get-ChildItem -LiteralPath (Join-Path $profile 'updates') -Directory -Filter 'previous-*').Count -eq 0) 'A finished transaction retained an unnecessary program backup.'
            }
            if ($mode -eq 'installer-failure') {
                Check (!(Test-Path -LiteralPath (Join-Path $profile 'handoff-0.1.8.json'))) 'An untouched original was treated as an installed candidate.'
                Check (@(Get-ChildItem -LiteralPath $scenario -Directory -Filter '*.restore-*').Count -eq 0) 'Installer rejection created an unnecessary rollback tree.'
            }
            if ($mode -eq 'startup-failure') {
                $rollback = Wait-File (Join-Path $profile 'handoff-0.1.7.json')
                $backupPrefix = Join-Path $profile 'updates/previous-'
                Check ($rollback.stop -and $rollback.executable.StartsWith($backupPrefix, [StringComparison]::OrdinalIgnoreCase)) 'Rollback did not stop the environment through the backed-up original backend.'
                Check (!(Test-Path -LiteralPath (Join-Path $profile 'handoff-0.1.8.json'))) 'Rollback executed the failed candidate backend.'
            }
            $results += @{scenario = $mode; passed = $true; signatureVerification = $true; personalDataPreserved = $true}
            Write-Host "PASS: complete Windows update transaction ($mode)."
        } catch {
            $diagnostics = @{
                initialInstaller = Read-InstallerDiagnostic $initialDiagnostic
                initialFileHelper = Read-InstallerDiagnostic "$initialDiagnostic.helper.json"
                updateInstaller = Read-InstallerDiagnostic $updateDiagnostic
                updateFileHelper = Read-InstallerDiagnostic "$updateDiagnostic.helper.json"
            }
            $results += @{scenario = $mode; passed = $false; error = $_.Exception.Message; diagnostics = $diagnostics}
            Write-Host "Windows installer diagnostics ($mode): $($diagnostics | ConvertTo-Json -Depth 6 -Compress)"
            throw
        } finally {
            if ($lockedRegistration) { Unlock-RegistrationValues }
            if ($disk) { $disk.Dispose() }
            Write-Text (Join-Path $profile 'release.json') '{}'
            foreach ($owned in @($parent, $helper, $holder)) {
                if (!$owned) { continue }
                try { if (!$owned.WaitForExit(10000)) { $owned.Kill($true); $owned.WaitForExit() } } finally { $owned.Dispose() }
            }
            foreach ($name in @('candidate','reopened')) {
                $record = Join-Path $profile ($name + '.json')
                if (!(Test-Path -LiteralPath $record)) { continue }
                $pidValue = (Get-Content -LiteralPath $record -Raw | ConvertFrom-Json).pid
                $owned = Get-Process -Id $pidValue -ErrorAction SilentlyContinue
                if ($owned) {
                    try {
                        if ($owned.MainModule.FileName -eq (Join-Path $target 'Cage.exe') -and !$owned.WaitForExit(10000)) { $owned.Kill(); $owned.WaitForExit() }
                    } finally { $owned.Dispose() }
                }
            }
            if (Test-Path $registration) {
                Check ((Get-ItemProperty $registration).InstallLocation -eq $target) 'Fixture registration changed owner; retained for inspection.'
                Remove-Item -LiteralPath $registration -Recurse
            }
        }
    }
    $passed = $true
} finally {
    @{success = $passed; scenarios = $results; transport = 'local fixture'; readiness = 'headless acknowledgement'} | ConvertTo-Json -Depth 8 | Set-Content -LiteralPath $reportPath
    if ($certificate) {
        foreach ($storeName in @('Root','TrustedPublisher')) { Remove-Item "Cert:\LocalMachine\$storeName\$($certificate.Thumbprint)" -Force -ErrorAction SilentlyContinue }
        Remove-Item "Cert:\CurrentUser\My\$($certificate.Thumbprint)" -DeleteKey -Force -ErrorAction SilentlyContinue
    }
    # All paths below were created by this invocation. Preserve a failed run.
    if ($passed) { Remove-Item -LiteralPath $root -Recurse -Force }
    else { Write-Warning "Update fixture evidence retained at $root" }
    Write-Host "Windows update report: $reportPath"
}
