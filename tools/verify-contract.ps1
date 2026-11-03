# tools/verify-contract.ps1
#
# 跨服务契约门禁（只读）。检查的是「共享层被绕过」而不是「文件是否逐字节相同」：
# 一旦共享模块落地，漂移就不该再靠比对副本来发现，而应靠「有没有绕开共享层」。
#
# 退出码：0 = 通过；1 = 有 violation；2 = 路径不对。
param(
    [string]$Root = (Split-Path -Parent $PSScriptRoot)
)

$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [System.Text.Encoding]::UTF8
$OutputEncoding = [System.Text.Encoding]::UTF8

$backend = Join-Path $Root 'media-platform-backend'
if (-not (Test-Path $backend)) { Write-Host "backend not found: $backend" -ForegroundColor Red; exit 2 }

$violations = New-Object System.Collections.Generic.List[string]
function Add-Violation([string]$kind, [string]$detail, [string]$where) {
    $script:violations.Add(("{0,-24} {1}  <- {2}" -f $kind, $detail, $where))
}
function Rel([string]$p) { $p.Replace($backend + '\', '') }

# ---------------------------------------------------------------- Java
$services = @('auth-service', 'user-service', 'product-service', 'order-service', 'gateway-service')

# 1) 各服务不得再有本地 common 包
foreach ($svc in $services) {
    $src = Join-Path $backend "$svc\src\main\java"
    if (-not (Test-Path $src)) { continue }
    Get-ChildItem $src -Recurse -Directory -Filter 'common' | ForEach-Object {
        Add-Violation 'JAVA_LOCAL_COMMON' '服务内仍有 common 目录，应改用 platform-contract / platform-web' (Rel $_.FullName)
    }
}

# 2) 每个服务 pom 必须以根 pom 为 parent
foreach ($svc in $services) {
    $pom = Join-Path $backend "$svc\pom.xml"
    if (-not (Test-Path $pom)) { continue }
    $text = Get-Content -LiteralPath $pom -Raw -Encoding UTF8
    if ($text -notmatch '<artifactId>\s*media-platform-backend\s*</artifactId>') {
        Add-Violation 'JAVA_PARENT_MISSING' 'pom 未以 media-platform-backend 为 parent' "$svc/pom.xml"
    }
    if ($text -match '<artifactId>\s*spring-boot-starter-parent\s*</artifactId>') {
        Add-Violation 'JAVA_PARENT_BYPASS' '服务 pom 仍直接继承 spring-boot-starter-parent' "$svc/pom.xml"
    }
}

# 3) Dubbo 契约只允许出现在 platform-api（provider 只允许 *Impl）
$contractNames = 'ProductRpcService', 'StockRpcService', 'UserDubboService'
foreach ($svc in $services) {
    $src = Join-Path $backend "$svc\src\main\java"
    if (-not (Test-Path $src)) { continue }
    foreach ($name in $contractNames) {
        Get-ChildItem $src -Recurse -Filter "$name.java" -ErrorAction SilentlyContinue | ForEach-Object {
            Add-Violation 'RPC_CONTRACT_COPY' "RPC 契约 $name 应只存在于 platform-api" (Rel $_.FullName)
        }
    }
}

# 4) 网关只允许通过 GatewayJson 序列化错误体，不得手拼 JSON
$gw = Join-Path $backend 'gateway-service\src\main\java'
if (Test-Path $gw) {
    Get-ChildItem $gw -Recurse -Filter *.java | Where-Object { $_.Name -ne 'GatewayJson.java' } | ForEach-Object {
        $text = Get-Content -LiteralPath $_.FullName -Raw -Encoding UTF8
        if ($text -match '\\"code\\"\s*:') {
            Add-Violation 'GATEWAY_HANDWRITTEN_JSON' '网关错误响应应走 GatewayJson.write(...)' (Rel $_.FullName)
        }
    }
}

# 5) platform-contract 必须是纯契约：不能依赖 servlet/web 栈
$contractPom = Join-Path $backend 'platform-contract\pom.xml'
if (Test-Path $contractPom) {
    $text = Get-Content -LiteralPath $contractPom -Raw -Encoding UTF8
    if ($text -match 'spring-boot-starter-web|spring-boot-starter-validation|spring-webmvc') {
        Add-Violation 'CONTRACT_NOT_PURE' 'platform-contract 不得依赖 servlet / web 栈' 'platform-contract/pom.xml'
    }
}

# ---------------------------------------------------------------- 错误码段
# Java 域码：每个服务只能在自己的段里加码
$javaSegments = @{
    'product' = @(@(40410, 40419), @(40910, 40919))
    'order'   = @(@(40420, 40429), @(40920, 40929))
    'user'    = @(@(40430, 40439), @(40930, 40939))
}
$javaPkg = @{ 'product' = 'product'; 'order' = 'order'; 'user' = 'userservice' }
$svcMap = @{ 'product' = 'product-service'; 'order' = 'order-service'; 'user' = 'user-service' }

$domainCodes = @{}   # code -> @(domain/name)
foreach ($domain in $javaSegments.Keys) {
    $file = Join-Path $backend "$($svcMap[$domain])\src\main\java\com\example\$($javaPkg[$domain])\errcode\DomainErrorCode.java"
    if (-not (Test-Path $file)) {
        Add-Violation 'DOMAIN_ERRCODE_MISSING' "$domain 缺少 errcode/DomainErrorCode.java" $domain
        continue
    }
    $text = Get-Content -LiteralPath $file -Raw -Encoding UTF8
    foreach ($m in [regex]::Matches($text, '(?m)^\s*([A-Z][A-Z0-9_]*)\s*\(\s*(\d{3,6})\s*,')) {
        $name = $m.Groups[1].Value
        $code = [int]$m.Groups[2].Value
        $ok = $false
        foreach ($seg in $javaSegments[$domain]) {
            if ($code -ge $seg[0] -and $code -le $seg[1]) { $ok = $true }
        }
        if (-not $ok) {
            Add-Violation 'JAVA_CODE_OUT_OF_SEGMENT' "$domain.$name = $code 不在本域段内" (Rel $file)
        }
        if (-not $domainCodes.ContainsKey($code)) { $domainCodes[$code] = @() }
        $domainCodes[$code] += "$domain.$name"
    }
}

# Go 域码：video 404xx/6xxxx、live 7xxxx、danmaku 4044x/8xxxx（40001 为撤回超窗的既定复用）
$goSegments = @{
    'video'   = @(@(40401, 40409), @(60001, 60099))
    'live'    = @(, @(70001, 70099))
    'danmaku' = @(@(40440, 40449), @(80001, 80099), @(40001, 40001))
}
foreach ($domain in $goSegments.Keys) {
    $file = Join-Path $backend "internal\$domain\errcode\codes.go"
    if (-not (Test-Path $file)) {
        Add-Violation 'DOMAIN_ERRCODE_MISSING' "$domain 缺少 internal/$domain/errcode/codes.go" $domain
        continue
    }
    $text = Get-Content -LiteralPath $file -Raw -Encoding UTF8
    foreach ($m in [regex]::Matches($text, '(?m)^\s*([A-Z][A-Za-z0-9_]*)\s*=\s*errs\.ErrorCode\{\s*Code:\s*(\d{3,6})')) {
        $name = $m.Groups[1].Value
        $code = [int]$m.Groups[2].Value
        $ok = $false
        foreach ($seg in $goSegments[$domain]) {
            if ($code -ge $seg[0] -and $code -le $seg[1]) { $ok = $true }
        }
        if (-not $ok) {
            Add-Violation 'GO_CODE_OUT_OF_SEGMENT' "$domain.$name = $code 不在本域段内" (Rel $file)
        }
        if (-not $domainCodes.ContainsKey($code)) { $domainCodes[$code] = @() }
        $domainCodes[$code] += "$domain.$name"
    }
}

# 同一个数字不得被两个域用作不同语义
foreach ($code in ($domainCodes.Keys | Sort-Object)) {
    $owners = @($domainCodes[$code] | Sort-Object -Unique)
    $domains = @($owners | ForEach-Object { ($_ -split '\.')[0] } | Sort-Object -Unique)
    if ($domains.Count -gt 1 -and $code -ne 40001) {
        Add-Violation 'CODE_CROSS_DOMAIN' ("{0} 同时被 {1} 使用" -f $code, ($owners -join ', ')) '错误码总表'
    }
}

# ---------------------------------------------------------------- Go 布局
$goMod = Join-Path $backend 'go.mod'
if (-not (Test-Path $goMod)) {
    Add-Violation 'GO_MODULE_MISSING' '后端根缺少 go.mod（Go 应为单 module）' 'go.mod'
}
else {
    $first = (Get-Content -LiteralPath $goMod -TotalCount 1 -Encoding UTF8).Trim()
    if ($first -ne 'module github.com/example/media-platform') {
        Add-Violation 'GO_MODULE_NAME' "go.mod module 应为 github.com/example/media-platform，实际 $first" 'go.mod'
    }
}

foreach ($svc in 'video', 'live', 'danmaku') {
    if (Test-Path (Join-Path $backend "$svc-service-go\go.mod")) {
        Add-Violation 'GO_NESTED_MODULE' "仍存在独立 module $svc-service-go/go.mod" "$svc-service-go"
    }
}

Get-ChildItem $backend -Recurse -Filter *.go | ForEach-Object {
    $text = Get-Content -LiteralPath $_.FullName -Raw -Encoding UTF8
    if ($text -match 'github\.com/example/(video|live|danmaku)-service-go') {
        Add-Violation 'GO_STALE_IMPORT' '仍引用旧 module 路径，应指向 github.com/example/media-platform' (Rel $_.FullName)
    }
}

# ---------------------------------------------------------------- 汇总
if ($violations.Count -eq 0) {
    Write-Host "violations: 0" -ForegroundColor Green
    exit 0
}

Write-Host "violations: $($violations.Count)" -ForegroundColor Red
$violations | ForEach-Object { Write-Host "  $_" }
exit 1
