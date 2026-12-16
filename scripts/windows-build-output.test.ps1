#requires -Version 7.0
. (Join-Path $PSScriptRoot 'windows-common.ps1')

$root = Join-Path ([IO.Path]::GetTempPath()) ('build-output-' + [guid]::NewGuid().ToString('N'))
$app = Join-Path $root 'stage/app'
$output = Join-Path $root 'out'
[IO.Directory]::CreateDirectory("$app/resources") | Out-Null
try {
    [IO.Directory]::CreateDirectory($output) | Out-Null
    [IO.File]::WriteAllText("$output/Cage.install-id", 'io.github.lee-xeo.claude-cage')
    [IO.File]::WriteAllText("$output/original", 'old')
    [IO.File]::WriteAllText("$app/resources/keep", 'new')
    [IO.File]::WriteAllText("$app/first", 'new')
    [IO.File]::WriteAllText("$app/locked", 'new')

    function Assert-Rollback([string]$Candidate) {
        $failed = $false
        try { Publish-WindowsBuild $Candidate $output } catch { $failed = $true }
        if (-not $failed -or [IO.File]::ReadAllText("$output/original") -ne 'old' -or
            (Test-Path "$output/first") -or -not (Test-Path "$app/first") -or -not (Test-Path "$app/locked")) {
            throw 'An unsuccessful build publish left a partial build or lost the previous output.'
        }
    }

    Assert-Rollback "$root/absent"
    [IO.Directory]::CreateDirectory("$output/CageData") | Out-Null
    Assert-Rollback $app
    [IO.Directory]::Delete("$output/CageData")

    if ($IsWindows) {
        # Open without FileShare.Delete, just like the exiting workbench.
        $lock = [IO.File]::Open("$app/locked", 'Open', 'Read', 'Read')
        try {
            [IO.File]::WriteAllText("$app/Cage.exe", 'fixture')
            [IO.File]::WriteAllText("$app/resources/cage.exe", 'fixture')
            Wait-WindowsWorkbenchFiles $app
            Assert-Rollback $app
        } finally { $lock.Dispose() }
        Write-Host 'Persistent sharing conflict restored the complete previous build.'

        $lock = [IO.File]::Open("$app/locked", 'Open', 'Read', 'Read')
        $release = Start-ThreadJob -ArgumentList $lock -ScriptBlock {
            param($handle)
            Start-Sleep -Milliseconds 200
            $handle.Dispose()
        }
        try { Publish-WindowsBuild $app $output } finally {
            $lock.Dispose()
            Receive-Job -Job $release -Wait -AutoRemoveJob
        }
    } else {
        Write-Host 'Skipping Windows sharing conflicts on this host.'
        Publish-WindowsBuild $app $output
    }
    if ((Test-Path "$output/app") -or (Test-Path "$output/original") -or (Test-Path $app) -or
        [IO.File]::ReadAllText("$output/resources/keep") -ne 'new' -or
        [IO.File]::ReadAllText("$output/locked") -ne 'new' -or
        @(Get-ChildItem $root -Filter 'out.previous-*').Count) {
        throw 'Publication left a nested, incomplete or obsolete build.'
    }
    Write-Host 'Published a complete replacement without nesting.'
} finally {
    [IO.Directory]::Delete($root, $true)
}
