# Syncs Single-Source-of-Truth Postman assets into Test Studio's embedded dist/data folder.
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
$postmanDir = Join-Path $root 'testing\postman'
$studioDataDir = Join-Path $root 'testing\teststudio\dist\data'

New-Item -ItemType Directory -Force -Path $studioDataDir | Out-Null
Copy-Item -Path (Join-Path $postmanDir 'Livestream_App.postman_collection.json') -Destination (Join-Path $studioDataDir 'collection.json') -Force
Copy-Item -Path (Join-Path $postmanDir 'Livestream_Local.postman_environment.json') -Destination (Join-Path $studioDataDir 'environment.json') -Force
Copy-Item -Path (Join-Path $postmanDir 'fixtures\avatar.png') -Destination (Join-Path $studioDataDir 'avatar.png') -Force

Write-Host "Synced Postman assets to testing/teststudio/dist/data/"
