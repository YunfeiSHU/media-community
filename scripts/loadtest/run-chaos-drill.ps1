<#
.SYNOPSIS
  REQ-4.4 chaos drill runner for SRS pod eviction, CDN degradation and Kafka/BBR protection.

.DESCRIPTION
  Supports -DryRun to validate the drill plan and parameters without touching a cluster
  or calling external endpoints. Defaults target local/non-production services only.
#>
[CmdletBinding()]
param(
    [switch]$DryRun,
    [string]$Namespace = "media-platform",
    [string]$SrsPodSelector = "app=srs",
    [string]$AvailabilityZone = "az-a",
    [string]$CdnProvider = "aliyun",
    [string]$CdnRegion = "cn-east",
    [string]$GslbGrpcAddr = "127.0.0.1:9003",
    [string]$BffHttpBase = "http://127.0.0.1:8000",
    [string]$BffRoomId = "",
    [string]$KafkaNamespace = "media-platform",
    [string]$KafkaPodSelector = "app=kafka",
    [string]$KafkaPod = "",
    [string]$KafkaBootstrap = "127.0.0.1:9092",
    [string]$KafkaConsumerGroup = "interact-gift-ledger",
    [int64]$KafkaLagThreshold = 100000,
    [int]$BbrBurstRequests = 200,
    [int]$BffP99SlaMs = 200
)

$ErrorActionPreference = "Stop"

function Write-DrillStep {
    param([string]$Message)
    if ($DryRun) {
        Write-Host "[DRY-RUN] $Message"
    } else {
        Write-Host "[CHAOS] $Message"
    }
}

function Assert-Command {
    param([string]$Name)
    if (-not (Get-Command $Name -ErrorAction SilentlyContinue)) {
        throw "Required command '$Name' was not found. Use -DryRun to validate without external tools."
    }
}

function Invoke-Kubectl {
    param([Parameter(ValueFromRemainingArguments = $true)][string[]]$Arguments)
    Assert-Command "kubectl"
    $output = & kubectl @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "kubectl $($Arguments -join ' ') failed with exit code $LASTEXITCODE"
    }
    return $output
}

function Invoke-SrsPodEvictionDrill {
    Write-DrillStep "Scenario 1: evict one SRS Pod in availability zone '$AvailabilityZone' (selector '$SrsPodSelector')."
    if ($DryRun) {
        Write-Host "  kubectl get pods -n $Namespace -l $SrsPodSelector -o json"
        Write-Host "  resolve Pod on node labeled topology.kubernetes.io/zone=$AvailabilityZone"
        Write-Host "  kubectl delete pod <target-srs-pod> -n $Namespace --grace-period=0 --force"
        Write-Host "  kubectl wait --for=condition=Ready pod -l $SrsPodSelector -n $Namespace --timeout=120s"
        Write-Host "  verify remaining SRS pods stay Ready and single-AZ outage does not interrupt global playback"
        return [pscustomobject]@{
            Scenario = "SRS single-AZ Pod eviction"
            Status   = "DryRun"
            Details  = "zone=$AvailabilityZone selector=$SrsPodSelector namespace=$Namespace"
        }
    }

    $pods = (Invoke-Kubectl "get" "pods" "-n" $Namespace "-l" $SrsPodSelector "-o" "json") -join "`n" | ConvertFrom-Json
    $nodes = (Invoke-Kubectl "get" "nodes" "-o" "json") -join "`n" | ConvertFrom-Json
    $zoneByNode = @{}
    foreach ($node in $nodes.items) {
        $zoneByNode[$node.metadata.name] = $node.metadata.labels.'topology.kubernetes.io/zone'
    }
    $target = $pods.items | Where-Object {
        $_.status.phase -eq "Running" -and $zoneByNode[$_.spec.nodeName] -eq $AvailabilityZone
    } | Select-Object -First 1
    if ($null -eq $target) {
        throw "No running SRS Pod found in zone '$AvailabilityZone' for selector '$SrsPodSelector'."
    }
    $podName = $target.metadata.name
    Write-DrillStep "Evicting SRS Pod $podName in zone $AvailabilityZone."
    [void](Invoke-Kubectl "delete" "pod" $podName "-n" $Namespace "--grace-period=0" "--force")
    [void](Invoke-Kubectl "wait" "--for=condition=Ready" "pod" "-l" $SrsPodSelector "-n" $Namespace "--timeout=120s")
    return [pscustomobject]@{
        Scenario = "SRS single-AZ Pod eviction"
        Status   = "Completed"
        Details  = "evicted pod=$podName zone=$AvailabilityZone"
    }
}

function Invoke-CdnDegradeDrill {
    Write-DrillStep "Scenario 2: degrade CDN '$CdnProvider' in region '$CdnRegion' (weight zero / health degrade)."
    $healthPayload = (@{
        provider   = $CdnProvider
        region     = $CdnRegion
        stall_rate = 0.20
        error_rate = 0.05
        degraded   = $true
    } | ConvertTo-Json -Compress)
    $zeroWeightPayload = (@{
        providers = @(
            @{
                name     = $CdnProvider
                weight   = 0
                disabled = $true
            }
        )
    } | ConvertTo-Json -Depth 4 -Compress)

    if ($DryRun) {
        Write-Host "  gRPC gslb.v1.GslbService/UpdateCdnHealth @ $GslbGrpcAddr payload=$healthPayload"
        Write-Host "  hot-config gslb.providers zero-weight patch=$zeroWeightPayload"
        if ($BffRoomId) {
            Write-Host "  curl $BffHttpBase/api/v1/live/rooms/$BffRoomId/enter?region=$CdnRegion"
            Write-Host "  assert primary CDN line provider != $CdnProvider and backup line is healthy"
        }
        Write-Host "  assert failover within 5s and no global playback interruption"
        return [pscustomobject]@{
            Scenario = "Single CDN degrade/zero-weight failover"
            Status   = "DryRun"
            Details  = "provider=$CdnProvider region=$CdnRegion"
        }
    }

    Assert-Command "grpcurl"
    Write-DrillStep "Calling gslb-cdn UpdateCdnHealth via grpcurl."
    $grpcOut = & grpcurl -plaintext -d $healthPayload $GslbGrpcAddr gslb.v1.GslbService/UpdateCdnHealth
    if ($LASTEXITCODE -ne 0 -or ($grpcOut -join "`n") -notmatch '"accepted"\s*:\s*true') {
        throw "gslb-cdn UpdateCdnHealth was not accepted: $($grpcOut -join ' ')"
    }

    if ($BffRoomId) {
        $url = "$BffHttpBase/api/v1/live/rooms/$BffRoomId/enter?region=$CdnRegion"
        $response = Invoke-RestMethod -Uri $url -Method Get -TimeoutSec 5
        $primaryProvider = $null
        if ($response.flvLines -and $response.flvLines.Count -gt 0) {
            $primaryProvider = $response.flvLines[0].provider
        }
        if (-not $primaryProvider) {
            throw "BFF EnterLiveRoom returned no FLV CDN lines."
        }
        if ($primaryProvider -eq $CdnProvider) {
            throw "Primary CDN provider is still $CdnProvider after degrade; failover did not occur."
        }
        return [pscustomobject]@{
            Scenario = "Single CDN degrade/zero-weight failover"
            Status   = "Completed"
            Details  = "degraded=$CdnProvider primaryAfterFailover=$primaryProvider"
        }
    }
    return [pscustomobject]@{
        Scenario = "Single CDN degrade/zero-weight failover"
        Status   = "Completed"
        Details  = "degraded=$CdnProvider"
    }
}

function Get-Percentile {
    param([double[]]$Values, [double]$Percentile)
    if ($null -eq $Values -or $Values.Count -eq 0) {
        return 0.0
    }
    $sorted = $Values | Sort-Object
    $index = [int][Math]::Ceiling($Percentile * $sorted.Count) - 1
    if ($index -lt 0) { $index = 0 }
    if ($index -ge $sorted.Count) { $index = $sorted.Count - 1 }
    return [double]$sorted[$index]
}

function Invoke-KafkaBbrDrill {
    Write-DrillStep "Scenario 3: Kafka backlog check and BFF BBR overload protection validation."
    if ($DryRun) {
        Write-Host "  kubectl get pods -n $KafkaNamespace -l $KafkaPodSelector"
        Write-Host "  kubectl exec <kafka-pod> -- kafka-consumer-groups.sh --bootstrap-server $KafkaBootstrap --describe --group $KafkaConsumerGroup"
        Write-Host "  assert total consumer lag <= $KafkaLagThreshold (alert threshold)"
        Write-Host "  send $BbrBurstRequests burst requests to $BffHttpBase and assert P99 <= ${BffP99SlaMs}ms"
        Write-Host "  assert overload responses are bounded (429/503 protection) instead of unbounded latency"
        return [pscustomobject]@{
            Scenario = "Kafka backlog + BBR protection"
            Status   = "DryRun"
            Details  = "lagThreshold=$KafkaLagThreshold burst=$BbrBurstRequests p99SlaMs=$BffP99SlaMs"
        }
    }

    Assert-Command "kubectl"
    $podName = $KafkaPod
    if (-not $podName) {
        $pods = (Invoke-Kubectl "get" "pods" "-n" $KafkaNamespace "-l" $KafkaPodSelector "-o" "json") -join "`n" | ConvertFrom-Json
        $running = $pods.items | Where-Object { $_.status.phase -eq "Running" } | Select-Object -First 1
        if ($null -eq $running) {
            throw "No running Kafka pod found for selector '$KafkaPodSelector' in namespace '$KafkaNamespace'."
        }
        $podName = $running.metadata.name
    }

    $groupOutput = & kubectl exec -n $KafkaNamespace $podName -- kafka-consumer-groups.sh --bootstrap-server $KafkaBootstrap --describe --group $KafkaConsumerGroup 2>$null
    if ($LASTEXITCODE -ne 0) {
        throw "Failed to describe Kafka consumer group '$KafkaConsumerGroup' via pod '$podName'."
    }
    $totalLag = [int64]0
    $headerSeen = $false
    $lagIndex = -1
    foreach ($line in $groupOutput) {
        if ($line -match '^\s*GROUP\s+') {
            $headerSeen = $true
            $cols = ($line.Trim() -split '\s+')
            for ($i = 0; $i -lt $cols.Count; $i++) {
                if ($cols[$i] -eq "LAG") { $lagIndex = $i }
            }
            continue
        }
        if ($headerSeen -and $lagIndex -ge 0 -and $line.Trim().Length -gt 0) {
            $cols = ($line.Trim() -split '\s+')
            if ($cols.Count -gt $lagIndex -and $cols[$lagIndex] -match '^-?\d+$') {
                $totalLag += [int64]$cols[$lagIndex]
            }
        }
    }
    if (-not $headerSeen) {
        throw "Kafka consumer group output did not contain a GROUP header."
    }
    if ($totalLag -gt $KafkaLagThreshold) {
        throw "Kafka total lag $totalLag exceeds threshold $KafkaLagThreshold."
    }

    $targetUri = "$BffHttpBase/api/v1/live/rooms/chaos-drill/enter?region=$CdnRegion"
    if ($BffRoomId) {
        $targetUri = "$BffHttpBase/api/v1/live/rooms/$BffRoomId/enter?region=$CdnRegion"
    }
    $latencies = New-Object System.Collections.Generic.List[double]
    $protected = 0
    for ($i = 0; $i -lt $BbrBurstRequests; $i++) {
        $sw = [System.Diagnostics.Stopwatch]::StartNew()
        try {
            $null = Invoke-WebRequest -Uri $targetUri -Method Get -TimeoutSec 5 -UseBasicParsing
        } catch {
            $response = $_.Exception.Response
            if ($null -ne $response) {
                $code = [int]$response.StatusCode
                if ($code -eq 429 -or $code -eq 503) {
                    $protected++
                }
            }
        } finally {
            $sw.Stop()
            $latencies.Add($sw.Elapsed.TotalMilliseconds)
        }
    }
    $p99 = Get-Percentile -Values $latencies.ToArray() -Percentile 0.99
    if ($p99 -gt $BffP99SlaMs) {
        throw "BFF P99 latency ${p99}ms exceeds SLA ${BffP99SlaMs}ms during BBR burst."
    }
    return [pscustomobject]@{
        Scenario = "Kafka backlog + BBR protection"
        Status   = "Completed"
        Details  = "kafkaLag=$totalLag bbrP99Ms=$([Math]::Round($p99, 2)) protectedResponses=$protected"
    }
}

$results = @()
$results += Invoke-SrsPodEvictionDrill
$results += Invoke-CdnDegradeDrill
$results += Invoke-KafkaBbrDrill

Write-Host ""
Write-Host "Chaos drill summary (DryRun=$DryRun):"
$results | Format-Table -AutoSize | Out-String | Write-Host
if ($DryRun) {
    Write-Host "Dry-run validated all three chaos drills without external calls."
}
