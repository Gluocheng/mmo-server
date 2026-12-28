# 启动 MMO 五节点（master -> login -> game -> gateway -> gm）
# 用法（在仓库根目录）:
#   powershell -ExecutionPolicy Bypass -File scripts/start.ps1
#   powershell -ExecutionPolicy Bypass -File scripts/start.ps1 -Build
#   powershell -ExecutionPolicy Bypass -File scripts/start.ps1 -SkipDockerNats
#   powershell -ExecutionPolicy Bypass -File scripts/start.ps1 -GMPort 19080
param(
    [string]$Profile = "configs/mmo-cluster.json",
    [int]$GMPort = 9080,
    [switch]$Build,
    [switch]$SkipDockerNats
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root

function Test-PortOpen([int]$Port) {
    $r = Test-NetConnection -ComputerName 127.0.0.1 -Port $Port -WarningAction SilentlyContinue
    return [bool]$r.TcpTestSucceeded
}

function Ensure-Dir([string]$Path) {
    if (-not (Test-Path $Path)) {
        New-Item -ItemType Directory -Path $Path | Out-Null
    }
}

function Ensure-GmConsole {
    $dir = Join-Path $root "web/gm-console"
    if (-not (Test-Path (Join-Path $dir "package.json"))) {
        return
    }
    if (-not (Get-Command npm -ErrorAction SilentlyContinue)) {
        Write-Warning "[build] npm not found; skip gm-console. GM will serve existing internal/gmapp/ui."
        return
    }
    Write-Host "[build] gm-console (vite)..."
    Push-Location $dir
    try {
        if (-not (Test-Path "node_modules")) {
            & npm install
            if ($LASTEXITCODE -ne 0) { throw "npm install failed" }
        }
        & npm run build
        if ($LASTEXITCODE -ne 0) { throw "npm run build failed" }
    } finally {
        Pop-Location
    }
}

function Ensure-Binaries {
    $targets = @(
        @{ Name = "master";  Path = "cmd/master" },
        @{ Name = "login";   Path = "cmd/login" },
        @{ Name = "game";    Path = "cmd/game" },
        @{ Name = "gateway"; Path = "cmd/gateway" },
        @{ Name = "gate-entry"; Path = "cmd/gate-entry" },
        @{ Name = "gm";      Path = "cmd/gm" }
    )
    $needBuild = $Build
    foreach ($t in $targets) {
        $exe = Join-Path $root ("bin/{0}.exe" -f $t.Name)
        if (-not (Test-Path $exe)) {
            $needBuild = $true
            break
        }
    }
    if (-not $needBuild) {
        return
    }
    Ensure-GmConsole
    Write-Host "[build] compiling five nodes..."
    Ensure-Dir (Join-Path $root "bin")
    foreach ($t in $targets) {
        $out = Join-Path $root ("bin/{0}.exe" -f $t.Name)
        & go build -o $out ("./{0}" -f $t.Path)
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed: $($t.Path)"
        }
    }
    Write-Host "[build] done."
}

function Ensure-Nats {
    if (Test-PortOpen 4222) {
        Write-Host "[nats] 4222 already open, skip."
        return
    }
    if ($SkipDockerNats) {
        throw "NATS (4222) is not reachable. Start nats-server or run without -SkipDockerNats."
    }
    if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
        throw "NATS (4222) is not reachable and docker is not available."
    }
    Write-Host "[nats] starting Docker container local-nats..."
    docker start local-nats 2>$null | Out-Null
    if ($LASTEXITCODE -ne 0) {
        docker run -d --name local-nats -p 4222:4222 nats:2.10-alpine | Out-Null
        if ($LASTEXITCODE -ne 0) {
            throw "failed to start NATS container local-nats"
        }
    }
    Start-Sleep -Seconds 2
    if (-not (Test-PortOpen 4222)) {
        throw "NATS still not listening on 4222"
    }
    Write-Host "[nats] ready."
}

function Start-GateEntry {
    if (Get-Command docker -ErrorAction SilentlyContinue) {
        $prev = $ErrorActionPreference
        $ErrorActionPreference = "Continue"
        docker stop mmo-gate-nginx 2>&1 | Out-Null
        $ErrorActionPreference = $prev
    }
    if (Get-Process -Name "gate-entry" -ErrorAction SilentlyContinue) {
        Write-Host "[gate-entry] already running, skip."
        Write-Host "[gate-entry] public ws://127.0.0.1:10100"
        return
    }
    $exe = Join-Path $root "bin/gate-entry.exe"
    if (-not (Test-Path $exe)) {
        & go build -o $exe ./cmd/gate-entry
        if ($LASTEXITCODE -ne 0) { throw "go build failed: cmd/gate-entry" }
    }
    Start-Process -FilePath $exe -ArgumentList @("-path=$Profile") -WorkingDirectory $root -WindowStyle Hidden | Out-Null
    Start-Sleep -Seconds 1
    if (-not (Get-Process -Name "gate-entry" -ErrorAction SilentlyContinue)) {
        throw "[gate-entry] failed to start"
    }
    Write-Host "[gate-entry] public ws://127.0.0.1:10100"
}

function Start-GMNode {
    param(
        [string]$HTTPAddr = ":9080",
        [string]$NATSAddr = "nats://127.0.0.1:4222",
        [string]$Prefix = "mmo",
        [string]$GameNode = "10001",
        [int]$WaitSec = 2
    )
    $procName = "gm"
    if (Get-Process -Name $procName -ErrorAction SilentlyContinue) {
        Write-Host "[gm] already running, skip."
        return
    }
    $exe = Join-Path $root "bin/gm.exe"
    if (-not (Test-Path $exe)) {
        throw "binary not found: $exe (run with -Build)"
    }
    if (-not $env:GM_BOOTSTRAP_USER) { $env:GM_BOOTSTRAP_USER = "admin" }
    if (-not $env:GM_BOOTSTRAP_PASSWORD) { $env:GM_BOOTSTRAP_PASSWORD = "admin123" }
    $procArgs = @("-http=$HTTPAddr", "-nats=$NATSAddr", "-prefix=$Prefix", "-game=$GameNode", "-path=$Profile", "-token=dev-gm-token")
    $errLog = Join-Path $root "logs/gm.stderr.log"
    if (Test-Path $errLog) { Remove-Item $errLog -Force }
    Start-Process `
        -FilePath $exe `
        -ArgumentList $procArgs `
        -WorkingDirectory $root `
        -WindowStyle Hidden `
        -RedirectStandardError $errLog | Out-Null
    Start-Sleep -Seconds $WaitSec
    if (-not (Get-Process -Name $procName -ErrorAction SilentlyContinue)) {
        $detail = ""
        if (Test-Path $errLog) { $detail = (Get-Content $errLog -Raw).Trim() }
        if ($detail) {
            throw "[gm] failed to start: $detail"
        }
        throw "[gm] failed to start, see logs/gm.stderr.log (recompile with -Build if binary is stale)"
    }
    Write-Host "[gm] started (http=$HTTPAddr, game=$GameNode)."
}

function Get-EnabledProfileNodes {
    param([string]$Kind)
    $file = Join-Path $root $Profile
    $nodes = @()
    if (Test-Path $file) {
        $json = Get-Content $file -Raw | ConvertFrom-Json
        $list = @($json.node.$Kind)
        foreach ($n in $list) {
            if ($null -eq $n) { continue }
            $enabled = $true
            if ($null -ne $n.enable) { $enabled = [bool]$n.enable }
            if ($enabled -and $n.node_id) {
                $nodes += [pscustomobject]@{
                    Id      = [string]$n.node_id
                    Address = [string]$n.address
                }
            }
        }
    }
    return $nodes
}

function Test-NodeProcessRunning {
    param(
        [string]$ProcessName,
        [string]$NodeID
    )
    $procs = Get-CimInstance Win32_Process -Filter "Name = '$ProcessName.exe'" -ErrorAction SilentlyContinue
    foreach ($p in @($procs)) {
        if ($p.CommandLine -and $p.CommandLine -like "*-node=$NodeID*") {
            return $true
        }
    }
    return $false
}

function Start-ProfileNode {
    param(
        [string]$ProcessName,
        [string]$NodeID,
        [int]$WaitSec = 2
    )
    if (Test-NodeProcessRunning -ProcessName $ProcessName -NodeID $NodeID) {
        Write-Host "[$ProcessName] $NodeID already running, skip."
        return
    }
    $exe = Join-Path $root "bin/$ProcessName.exe"
    if (-not (Test-Path $exe)) {
        throw "binary not found: $exe (run with -Build)"
    }
    $procArgs = @("-path=$Profile", "-node=$NodeID")
    Start-Process `
        -FilePath $exe `
        -ArgumentList $procArgs `
        -WorkingDirectory $root `
        -WindowStyle Hidden | Out-Null
    Start-Sleep -Seconds $WaitSec
    if (-not (Test-NodeProcessRunning -ProcessName $ProcessName -NodeID $NodeID)) {
        throw "[$ProcessName] $NodeID failed to start, see logs/"
    }
    Write-Host "[$ProcessName] started (node=$NodeID)."
}

function Write-GatewayAddresses {
    param($Gates)
    $any = $false
    foreach ($g in @($Gates)) {
        $addr = [string]$g.Address
        if ($addr -match '^:(\d+)$') {
            $any = $true
            Write-Host "[gateway] $($g.Id) internal ws://127.0.0.1:$($Matches[1])"
        } elseif ($addr) {
            $any = $true
            Write-Host "[gateway] $($g.Id) ws://$addr"
        }
    }
    if (-not $any) {
        Write-Warning "[gateway] no enabled gate address in $Profile"
    }
}

function Start-MMONode {
    param(
        [string]$ProcessName,
        [string]$NodeID,
        [int]$WaitSec = 2
    )
    if (Get-Process -Name $ProcessName -ErrorAction SilentlyContinue) {
        Write-Host "[$ProcessName] already running, skip."
        return
    }
    $exe = Join-Path $root "bin/$ProcessName.exe"
    if (-not (Test-Path $exe)) {
        throw "binary not found: $exe (run with -Build)"
    }
    $procArgs = @("-path=$Profile", "-node=$NodeID")
    Start-Process `
        -FilePath $exe `
        -ArgumentList $procArgs `
        -WorkingDirectory $root `
        -WindowStyle Hidden | Out-Null
    Start-Sleep -Seconds $WaitSec
    if (-not (Get-Process -Name $ProcessName -ErrorAction SilentlyContinue)) {
        throw "[$ProcessName] failed to start, see logs/${ProcessName}_*.log"
    }
    Write-Host "[$ProcessName] started (node=$NodeID)."
}

Write-Host "=== MMO server start ==="
Write-Host "root=$root"

Ensure-Dir (Join-Path $root "logs")
Ensure-Binaries

if (-not (Test-PortOpen 3306)) {
    Write-Warning "[mysql] 3306 not open — login may fail if MySQL is down."
}
if (-not (Test-PortOpen 6379)) {
    Write-Warning "[redis] 6379 not open — token/session may fail if Redis is down."
}

Ensure-Nats

Start-MMONode -ProcessName "master"  -NodeID "master-1" -WaitSec 2
foreach ($loginNode in @(Get-EnabledProfileNodes "login")) {
    Start-ProfileNode -ProcessName "login" -NodeID $loginNode.Id -WaitSec 2
}
Start-MMONode -ProcessName "game"    -NodeID "10001"    -WaitSec 2
$gates = @(Get-EnabledProfileNodes "gate")
foreach ($gateNode in $gates) {
    Start-ProfileNode -ProcessName "gateway" -NodeID $gateNode.Id -WaitSec 2
}

Start-GMNode -HTTPAddr ":$GMPort"

Write-GatewayAddresses $gates
Start-GateEntry

if (-not (Test-PortOpen $GMPort)) {
    Write-Warning "[gm] $GMPort not open yet - check logs/gm.stderr.log"
} else {
    Write-Host "[gm] console http://127.0.0.1:$GMPort/  (admin / admin123，生产请改 bootstrap 密码)"
    Write-Host "[gm] api     http://127.0.0.1:$GMPort/gm/health"
}

Write-Host "=== all nodes started ==="
Write-Host "logs: $root/logs"
Write-Host "stop: powershell -ExecutionPolicy Bypass -File scripts/stop.ps1"
