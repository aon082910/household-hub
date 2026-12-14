# Releases one version of Household Hub: tests, version bump, commit, tag, push, Docker image, Unraid template.
#   .\release.ps1 -Version 1.3.0 -Notes "short change note"
param([Parameter(Mandatory)][string]$Version, [Parameter(Mandatory)][string]$Notes)
$ErrorActionPreference = 'Continue'  # native tools write progress to stderr; exit codes are checked instead
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
Set-Location $here
$main = Join-Path $here 'cmd\hhub\main.go'
(Get-Content $main -Raw) -replace 'var version = "[^"]+"', "var version = `"$Version`"" | Set-Content $main -Encoding utf8 -NoNewline
$tpl = Join-Path $here 'unraid\household-hub.xml'
$x = Get-Content $tpl -Raw
$x = $x -replace '<Changes>', "<Changes>${Version}: $([Security.SecurityElement]::Escape($Notes)) "
$x = $x -replace '<Date>[^<]*</Date>', "<Date>$(Get-Date -Format yyyy-MM-dd)</Date>"
Set-Content $tpl $x -Encoding utf8 -NoNewline

& (Join-Path $here 'build.ps1') -Install
if ($LASTEXITCODE) { throw 'build failed' }

git add -A
# Notes go through a file: Windows PowerShell 5.1 breaks native arguments that contain double quotes.
$msg = Join-Path $env:TEMP 'hhub-release-msg.txt'
[IO.File]::WriteAllText($msg, "Household Hub ${Version}: $Notes`n`nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`n")
git -c user.name=aon082910 -c user.email=aon082910@users.noreply.github.com commit -q -F $msg
if ($LASTEXITCODE) { throw 'commit failed' }
git tag "v$Version"
git push -q origin main --tags
docker build --build-arg VERSION=$Version -t "allornothing/household-hub:$Version" -t allornothing/household-hub:latest .
if ($LASTEXITCODE) { throw 'docker build failed' }
docker push "allornothing/household-hub:$Version"
docker push allornothing/household-hub:latest
docker rmi "allornothing/household-hub:$Version" allornothing/household-hub:latest | Out-Null

# Windows build for the in-app updater
$zip = Join-Path $here 'dist\HouseholdHub-windows.zip'
Remove-Item $zip -ErrorAction SilentlyContinue
Compress-Archive -Path (Join-Path $here 'hhub.exe'), (Join-Path $here 'HouseholdHub.exe'), (Join-Path $here 'icon.ico'), (Join-Path $here 'icon.png') -DestinationPath $zip
$notesFile = Join-Path $env:TEMP 'hhub-release-notes.txt'
[IO.File]::WriteAllText($notesFile, $Notes)
gh release create "v$Version" $zip --repo aon082910/household-hub --title "Household Hub $Version" --notes-file $notesFile

$apps = 'D:\AI Projects\AoN-Unraid-Apps\AoN-Unraid-Apps'
Copy-Item $tpl (Join-Path $apps 'Household-Hub\household-hub.xml') -Force
Push-Location $apps
git add Household-Hub/household-hub.xml
git -c user.name=aon082910 -c user.email=aon082910@users.noreply.github.com commit -q -m "Household-Hub template: $Version`n`nCo-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>"
git push -q
Pop-Location
Remove-Item $msg, $notesFile -ErrorAction SilentlyContinue
Write-Host "Released $Version"
