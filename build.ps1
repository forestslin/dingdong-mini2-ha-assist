$ErrorActionPreference = "Stop"
New-Item -ItemType Directory -Force -Path "$PSScriptRoot\bin" | Out-Null
Push-Location "$PSScriptRoot\src"
$env:GOOS = "linux"
$env:GOARCH = "arm64"
$env:CGO_ENABLED = "0"
go build -ldflags="-s -w" -o "$PSScriptRoot\bin\ha-assist" .
Pop-Location
Get-Item "$PSScriptRoot\bin\ha-assist" | Select-Object Name, Length, LastWriteTime
Write-Host "Build OK -> bin\ha-assist"
