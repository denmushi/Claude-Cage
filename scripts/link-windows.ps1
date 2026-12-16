#requires -Version 7.0
# Restores the Git symbolic links of a checkout made without symbolic link
# support. Hard links (files) and junctions (directories) need neither
# Developer Mode nor administrator rights. FAT volumes use file copies instead.
# -Undo writes Git's placeholders back.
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
$git = Get-BuildCommand @('git')
$backupRoot = $null
$fileSystem = Get-WindowsBuildFileSystem (Resolve-WindowsBuildDirectory $Repository)
$copyFiles = $fileSystem -in @('exFAT', 'FAT', 'FAT32')
$restored = @(foreach ($link in $links) {
    $targetMatches = Test-WindowsRepositoryLink $link
    if ($targetMatches -and -not $Undo) { continue }
    $target = Get-Item -LiteralPath $link.Destination -Force -ErrorAction SilentlyContinue
    if (-not $Undo -and -not $target) { throw "The target of $($link.Path) is missing: $($link.Target)" }

    try { $existing = Get-Item -LiteralPath $link.Source -Force -ErrorAction Stop }
    catch [System.Management.Automation.ItemNotFoundException] { $existing = $null }
    if ($existing) {
        $reparse = $existing.Attributes -band [IO.FileAttributes]::ReparsePoint
        if ($existing -is [IO.DirectoryInfo] -and -not $reparse) { throw "Refusing to replace the directory $($link.Path)." }
        # Git's placeholder is exactly the UTF-8 target path. A stale hard link
        # and an independently edited file can have identical metadata.
        $placeholder = -not $reparse -and $existing.Length -eq [Text.Encoding]::UTF8.GetByteCount($link.Target) -and
            [IO.File]::ReadAllText($link.Source).Equals($link.Target, [StringComparison]::Ordinal)
        if (-not $targetMatches -and -not $placeholder) {
            if ($reparse) { throw "The working link $($link.Source) points somewhere other than its Git target. Move that link aside, then run this command again." }
            if (-not $backupRoot) {
                $gitDirectory = & $git -C $Repository rev-parse --absolute-git-dir
                $backupRoot = Join-Path $gitDirectory 'cage-link-backups' ([guid]::NewGuid().ToString('N'))
            }
            # A sibling backup would be packaged along with the Lima templates.
            $backup = Join-Path $backupRoot $link.Path
            [void][IO.Directory]::CreateDirectory((Split-Path $backup -Parent))
            [IO.File]::Copy($link.Source, $backup)
            Write-Warning "Preserved the previous working copy of $($link.Path) at $backup."
        } elseif ($Undo -and $existing -is [IO.DirectoryInfo]) {
            # Remove only the junction; git restore treats a directory as a tree.
            [IO.Directory]::Delete($link.Source)
        }
    }
    if ($Undo) {
        # Git unlinks the old file before writing, preserving its hard-link target.
        Invoke-BuildTool $git @('-C', $Repository, 'restore', '--', $link.Path)
        continue
    }

    if ($target -is [IO.DirectoryInfo]) {
        if ($copyFiles) { throw "Cannot create a junction for $($link.Path) on $fileSystem. Use a checkout on NTFS." }
        Remove-Item -LiteralPath $link.Source -Force -ErrorAction SilentlyContinue
        New-Item -ItemType Junction -Path $link.Source -Target $target.FullName | Out-Null
    } else {
        $temporary = $link.Source + '.cage-link-' + [guid]::NewGuid().ToString('N')
        if ($copyFiles) {
            [IO.File]::Copy($target.FullName, $temporary)
        } else {
            New-Item -ItemType HardLink -Path $temporary -Target $target.FullName | Out-Null
        }
        try { [IO.File]::Move($temporary, $link.Source, $true) }
        finally { Remove-Item -LiteralPath $temporary -Force -ErrorAction SilentlyContinue }
    }
    $link.Path
})
if ($Undo) {
    Write-Host "Restored $($links.Count) link entries to the state recorded by Git."
    return
}
Assert-WindowsRepositoryLinks $Repository
if ($restored.Count -eq 0) {
    Write-Host "All $($links.Count) Git symbolic links already match their targets."
    return
}
Write-Host "Restored $($restored.Count) of $($links.Count) Git symbolic links."
if ($copyFiles) { Write-Host "Used file copies because $fileSystem does not support hard links." }
Write-Warning ('git status now lists these files as modified. If git pull or a branch switch reports local changes in them, ' +
    'run .\scripts\link-windows.ps1 -Undo first, then run .\scripts\link-windows.ps1 again.')
