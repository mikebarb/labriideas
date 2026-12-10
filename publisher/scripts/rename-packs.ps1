[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)]
    [string]$Dir,

    [switch]$Apply,

    [switch]$Recurse
)

$ErrorActionPreference = 'Stop'

if (-not (Test-Path -LiteralPath $Dir -PathType Container)) {
    Write-Error "Not a directory: $Dir"
    exit 2
}

$files = @(Get-ChildItem -LiteralPath $Dir -Filter '*.stt.json' -File -Recurse:$Recurse)
if ($files.Count -eq 0) {
    Write-Host "No .stt.json files found in $Dir"
    exit 0
}

$plan   = New-Object System.Collections.Generic.List[object]
$errors = New-Object System.Collections.Generic.List[object]

$plannedDestinations = @{}

foreach ($f in $files) {
    $oldName = $f.Name
    $oldFull = $f.FullName

    try {
        $raw = [System.IO.File]::ReadAllText($oldFull)
    } catch {
        $errors.Add([pscustomobject]@{
            File   = $oldName
            Reason = "read failed: $($_.Exception.Message)"
        })
        continue
    }

    try {
        $pack = $raw | ConvertFrom-Json
    } catch {
        $errors.Add([pscustomobject]@{
            File   = $oldName
            Reason = "invalid JSON: $($_.Exception.Message)"
        })
        continue
    }

    $srcFile = $pack.source.file
    if ([string]::IsNullOrWhiteSpace($srcFile)) {
        $errors.Add([pscustomobject]@{
            File   = $oldName
            Reason = "pack has no source.file"
        })
        continue
    }
    if (-not $srcFile.ToLower().EndsWith('.mp3')) {
        $errors.Add([pscustomobject]@{
            File   = $oldName
            Reason = "source.file does not end in .mp3: $srcFile"
        })
        continue
    }

    $stem    = $srcFile.Substring(0, $srcFile.Length - 4)
    $newName = "$stem.stt.json"

    if ($newName -eq $oldName) {
        continue
    }

    $newFull = Join-Path $f.DirectoryName $newName

    if ($plannedDestinations.ContainsKey($newFull)) {
        $errors.Add([pscustomobject]@{
            File   = $oldName
            Reason = "target collides with another planned rename: $newName"
        })
        continue
    }
    if (Test-Path -LiteralPath $newFull) {
        $errors.Add([pscustomobject]@{
            File   = $oldName
            Reason = "target already exists on disk: $newName"
        })
        continue
    }

    $plannedDestinations[$newFull] = $oldName
    $plan.Add([pscustomobject]@{
        Old     = $oldName
        New     = $newName
        OldFull = $oldFull
        NewFull = $newFull
    })
}

$recLabel = ''
if ($Recurse) { $recLabel = ' (recursive)' }
Write-Host ""
Write-Host "Directory: $Dir"
Write-Host "Scanned:   $($files.Count) .stt.json file(s)$recLabel"
Write-Host ""

if ($plan.Count -eq 0 -and $errors.Count -eq 0) {
    Write-Host "All .stt.json files already conform to the expected naming -- nothing to do."
    exit 0
}

if ($plan.Count -gt 0) {
    Write-Host "PLANNED RENAMES ($($plan.Count)):" -ForegroundColor Cyan
    Write-Host ""
    foreach ($p in $plan) {
        Write-Host "  $($p.Old)"
        Write-Host "    -> $($p.New)"
    }
    Write-Host ""
}

if ($errors.Count -gt 0) {
    Write-Host "SKIPPED ($($errors.Count)) - not renamed:" -ForegroundColor Yellow
    Write-Host ""
    foreach ($e in $errors) {
        Write-Host "  $($e.File)" -ForegroundColor Yellow
        Write-Host "    reason: $($e.Reason)" -ForegroundColor Yellow
    }
    Write-Host ""
}

if (-not $Apply) {
    Write-Host "Dry run - no files changed. Re-run with -Apply to perform the renames."
    exit 0
}

if ($plan.Count -eq 0) {
    Write-Host "Nothing to apply."
    exit 0
}

Write-Host "Applying $($plan.Count) rename(s)..." -ForegroundColor Cyan
$success = 0
foreach ($p in $plan) {
    try {
        Rename-Item -LiteralPath $p.OldFull -NewName $p.New -ErrorAction Stop
        Write-Host "  OK   $($p.Old)" -ForegroundColor Green
        Write-Host "    -> $($p.New)" -ForegroundColor Green
        $success++
    } catch {
        Write-Host "  FAIL $($p.Old): $($_.Exception.Message)" -ForegroundColor Red
    }
}

Write-Host ""
Write-Host "Renamed $success of $($plan.Count)."
if ($errors.Count -gt 0) {
    Write-Host "$($errors.Count) file(s) were skipped - see the yellow section above." -ForegroundColor Yellow
    exit 1
}
