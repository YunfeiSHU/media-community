#requires -Version 7.4
# Local playback only. Reuse the repository's Postgres data and MinIO objects.
[CmdletBinding()]
param()
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path "$PSScriptRoot/../..").Path
$work = Join-Path $root 'tmp/vod-local'
New-Item -ItemType Directory -Force -Path $work | Out-Null

function Test-VodPort([int]$Port) {
    $socket = [System.Net.Sockets.TcpClient]::new()
    try {
        $socket.Connect('127.0.0.1', $Port)
        return $true
    } catch [System.Net.Sockets.SocketException] {
        return $false
    } finally {
        $socket.Dispose()
    }
}

function Start-VodProcess([string]$Name, [int]$Port, [hashtable]$Environment, [string[]]$Arguments) {
    $exe = if ($Name -eq 'temporal') { (Get-Command temporal -CommandType Application).Source }
           else { Join-Path $work "$Name.exe" }
    if (Test-VodPort $Port) {
        $listener = Get-NetTCPConnection -LocalPort $Port -State Listen | Select-Object -First 1
        if (!$listener -or (Get-Process -Id $listener.OwningProcess).Path -ne $exe) {
            throw "Port $Port is in use by another application. Expected $exe."
        }
        Write-Host "Reusing $Name on $Port"
        return
    }
    if ($Name -ne 'temporal') {
        go build -o $exe "./app/$Name/cmd/$Name"
        if ($LASTEXITCODE) { throw "Build failed for $Name" }
    }
    $options = @{
        FilePath = $exe
        WorkingDirectory = $root
        WindowStyle = 'Hidden'
        RedirectStandardOutput = "$work/$Name.log"
        RedirectStandardError = "$work/$Name.err"
        Environment = $Environment
        PassThru = $true
    }
    if ($Arguments) { $options.ArgumentList = $Arguments }
    $child = Start-Process @options
    for ($i = 0; $i -lt 120; $i++) {
        if ($child.HasExited) { break }
        if (Test-VodPort $Port) {
            Write-Host "$Name ready on $Port (PID $($child.Id))"
            return
        }
        Start-Sleep -Milliseconds 250
    }
    throw "$Name failed to listen on $Port. Check $work/$Name.err and $work/$Name.log"
}

Push-Location $root
try {
    $compose = 'local-infra/docker-compose.yml'
    $config = docker compose -f $compose config --format json | ConvertFrom-Json
    if ($LASTEXITCODE) { throw 'Cannot read local Docker Compose configuration.' }
    $db = $config.services.postgres.environment
    $storage = $config.services.minio.environment
    docker compose -f $compose up -d --no-recreate --no-deps postgres minio
    if ($LASTEXITCODE) { throw 'Start Docker Desktop and check the local containers.' }
    for ($i = 0; $i -lt 30; $i++) {
        docker compose -f $compose exec -T postgres pg_isready -q -U $db.POSTGRES_USER -d $db.POSTGRES_DB
        if (!$LASTEXITCODE) { break }
        Start-Sleep -Seconds 1
    }
    if ($LASTEXITCODE) { throw 'PostgreSQL did not become ready.' }
    $password = [uri]::EscapeDataString($db.POSTGRES_PASSWORD)
    $vod = '127.0.0.1:19001'
    $gslb = '127.0.0.1:9003'
    $drm = '127.0.0.1:9004'
    Start-VodProcess temporal 7233 @{} @('server','start-dev','--headless','--ip','127.0.0.1')
    Start-VodProcess media-vod 19001 @{
        VOD_GRPC_ADDR = $vod
        TEMPORAL_ADDR = '127.0.0.1:7233'
        DATABASE_URL = "postgresql://$($db.POSTGRES_USER):$password@127.0.0.1:5432/$($db.POSTGRES_DB)?sslmode=disable"
        MINIO_ENDPOINT = 'http://127.0.0.1:9000'
        MINIO_ACCESS_KEY = $storage.MINIO_ROOT_USER
        MINIO_SECRET_KEY = $storage.MINIO_ROOT_PASSWORD
    }
    Start-VodProcess gslb-cdn 9003 @{ GSLB_GRPC_ADDR = $gslb }
    Start-VodProcess drm-license 9004 @{ DRM_GRPC_ADDR = $drm; DRM_HTTP_ADDR = '127.0.0.1:8002' }
    Start-VodProcess bff-web 18080 @{
        BFF_HTTP_ADDR = '127.0.0.1:18080'
        VOD_GRPC_ADDR = $vod
        GSLB_GRPC_ADDR = $gslb
        DRM_GRPC_ADDR = $drm
    }
    $api = 'http://127.0.0.1:18080/api/v1/vod/videos'
    $list = Invoke-RestMethod -Uri "${api}?page.page=1&page.pageSize=50&onlyReady=true" -TimeoutSec 10
    Write-Host "VOD list OK. Ready videos on page 1: $($list.videos.Count)"
    if (!$list.videos) {
        Write-Warning 'No ready videos. Check the local PostgreSQL volume and vod.videos status.'
    } else {
        $id = [uri]::EscapeDataString($list.videos[0].videoId)
        $play = Invoke-RestMethod -Uri "$api/$id/playback" -TimeoutSec 10
        if ($play.video.videoId -ne $list.videos[0].videoId) { throw 'Playback metadata mismatch.' }
        $manifest = $play.video.hlsManifestPath
        if ($manifest -like '/vod-media/*') {
            Invoke-WebRequest -Method Head -Uri "http://127.0.0.1:9000$manifest" -TimeoutSec 10 | Out-Null
            Write-Host 'Playback API and sample MinIO HLS manifest OK.'
        } else {
            Write-Warning 'Playback metadata returned without a local HLS manifest. Check the media origin.'
        }
    }
} finally {
    Pop-Location
}
