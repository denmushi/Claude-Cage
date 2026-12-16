#requires -Version 7.0
. (Join-Path $PSScriptRoot 'windows-common.ps1')
$compiler = Get-BuildCommand @('makensis.exe', 'makensis')
$root = Join-Path ([IO.Path]::GetTempPath()) ('cage-nsis-options-' + [guid]::NewGuid().ToString('N'))
$null = New-Item -Path $root -ItemType Directory
$source = Join-Path $root 'fixture.nsi'
$setup = Join-Path $root 'fixture.exe'
$report = Join-Path $root 'options.txt'
$options = Join-Path $PSScriptRoot '../packaging/windows/CageInstallerOptions.nsh'
$exitCodes = Join-Path $PSScriptRoot '../packaging/windows/installer-exit-codes.nsh'
$directoryRules = Join-Path $PSScriptRoot '../packaging/windows/CageInstallerDirectory.nsh'
$preferred = Join-Path $root 'preferred drive'
$null = New-Item -ItemType Directory -Path $preferred
try {
    # Exercise the real parser and default-directory probe only in the fixture.
    @'
Unicode true
RequestExecutionLevel user
SilentInstall silent
!include "LogicLib.nsh"
!include "${EXIT_CODES}"
!include "${OPTIONS_FILE}"
!include "${DIRECTORY_RULES}"
OutFile "${SETUP}"
Function .onInit
  StrCpy $DesktopShortcut "1"
  StrCpy $StartMenuShortcuts "1"
  Call ParseCageInstallOptions
  StrCpy $INSTDIR "fallback"
  !insertmacro PreferWritableInstallParent "${PREFERRED}\" "${PREFERRED}\Cage"
  FileOpen $0 "${REPORT}.directory" w
  FileWrite $0 "$INSTDIR|$CageStageError"
  FileClose $0
  FileOpen $0 "${REPORT}" w
  FileWrite $0 "$CageInstallDirectory|$DesktopShortcut|$StartMenuShortcuts|$UpdateMode|$DiagnosticFile|$CageOptionError"
  FileClose $0
  ${If} $CageOptionError != ""
    SetErrorLevel 2
    Quit
  ${EndIf}
FunctionEnd
Section
SectionEnd
'@ | Set-Content -LiteralPath $source -Encoding utf8
    Invoke-BuildTool $compiler @('/V2', '/INPUTCHARSET', 'UTF8', "/DEXIT_CODES=$exitCodes", "/DOPTIONS_FILE=$options", "/DDIRECTORY_RULES=$directoryRules", "/DPREFERRED=$preferred", "/DSETUP=$setup", "/DREPORT=$report", $source)
    function Check-InstallerOptions([string]$Arguments, [int]$Code, [string]$Expected) {
        $process = Start-Process -FilePath $setup -ArgumentList $Arguments -PassThru
        try {
            if (-not $process.WaitForExit(15000)) { $process.Kill(); throw 'Installer argument fixture timed out.' }
            $actual = Get-Content -LiteralPath $report -Raw
            if ($process.ExitCode -ne $Code -or $actual -notmatch $Expected) {
                throw "Unexpected installer options for '$Arguments': exit $($process.ExitCode), '$actual'."
            }
        } finally { $process.Dispose() }
    }
    Check-InstallerOptions '/S /UPDATE /DESKTOPSHORTCUT=0 /STARTMENUSHORTCUT=1 /DIAGNOSTICS="D:\Test Folder\report.json" /D=D:\Cage Builds\Cage' 0 '^D:\\Cage Builds\\Cage\|0\|1\|1\|D:\\Test Folder\\report\.json\|$'
    Check-InstallerOptions '/S /STARTMENUSHORTCUT=0 /DESKTOPSHORTCUT=1' 0 '^\|1\|0\|0\|\|$'
    Check-InstallerOptions '/S /UPDATE /D=D:\Cage /DESKTOPSHORTCUT=0 /STARTMENUSHORTCUT=0' 2 '/D= must be the last option'
    Check-InstallerOptions '/S /D=D:\Cage /D=D:\Other' 2 '/D= must be the last option'
    Check-InstallerOptions '/S /D="D:\Cage Builds\Cage"' 2 '/D= must be the last option'
    Check-InstallerOptions '/S "/D=D:\Cage Builds\Cage"' 2 '/D= must be the last option'
    Check-InstallerOptions '/S /D=Cage' 2 '/D= must be the last option'
    Check-InstallerOptions '/S /DESKTOPSHORTCUT=00 /D=D:\Cage' 2 'DESKTOPSHORTCUT must be 0 or 1'
    if ((Get-Content -LiteralPath "$report.directory" -Raw) -ne ((Join-Path $preferred 'Cage') + '|')) { throw 'Writable preferred drive was skipped.' }
    if (Get-ChildItem -LiteralPath $preferred -Force) { throw 'Default-directory probe left a file or directory behind.' }

    # Isolate each denied operation in this fixture. The installer must report
    # the Win32 code captured at the failing call, not a later plugin error.
    $acl = Get-Acl -LiteralPath $preferred
    foreach ($case in @(
        @{ Rights = 'CreateFiles,CreateDirectories'; Expected = 'gettempfilename:5' },
        @{ Rights = 'CreateDirectories'; Expected = 'createdirectory:5' }
    )) {
        $denied = Get-Acl -LiteralPath $preferred
        $denied.AddAccessRule([Security.AccessControl.FileSystemAccessRule]::new(
            [Security.Principal.WindowsIdentity]::GetCurrent().User, $case.Rights, 'Deny'))
        try {
            Set-Acl -LiteralPath $preferred -AclObject $denied
            Check-InstallerOptions '/S' 0 '^\|1\|1\|0\|\|$'
            $actual = Get-Content -LiteralPath "$report.directory" -Raw
            if ($actual -cne "fallback|$($case.Expected)") { throw "Unexpected staging result after denying $($case.Rights): $actual" }
            if (Get-ChildItem -LiteralPath $preferred -Force) { throw 'Denied staging left a temporary file or directory behind.' }
        } finally { Set-Acl -LiteralPath $preferred -AclObject $acl }
    }
    Write-Host 'Windows installer argument and default-directory tests passed.'
} finally { Remove-Item -LiteralPath $root -Recurse -Force }
