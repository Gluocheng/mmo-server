# 先打包及独立签核，再 preflight、begin、人工停写备份、deploy、业务冒烟、finish。
# 仅用于专用的本地预发布栈。操作员负责隔离流量、停写、备份恢复和业务验收。
param(
    [Parameter(Mandatory=$true)]
    [ValidateSet("test","build","package","preflight","begin","deploy","release","rollback","smoke","finish","down")]
    [string]$Stage,
    [string]$Tag = "",
    [string]$BundleDir,
    [string]$StateDir,
    [ValidateSet("deploy","rollback")][string]$Mode = "deploy",
    [ValidateSet("player","config","both")][string]$Baseline,
    [ValidateRange(1,65535)][int]$GMPort = 19080,
    [switch]$Handover,
    [switch]$BusinessSmokePassed
)

$ErrorActionPreference = "Stop"
$root = Split-Path -Parent $PSScriptRoot
Set-Location $root
$imageName = "mmo-server"
# 仅启动应用与其必要服务，不接受环境或 .env 隐式开启压测服务。
[Environment]::SetEnvironmentVariable('COMPOSE_PROFILES',$null,'Process')
[Environment]::SetEnvironmentVariable('COMPOSE_ENV_FILES',$null,'Process')
$appServices = @('master','login','login2','game','gateway','gateway2','gate-entry','gm')
$services = @('nats') + $appServices
$natsImage = 'nats@sha256:b83efabe3e7def1e0a4a31ec6e078999bb17c80363f881df35edc70fcb6bb927'
if ($Handover -and ($Stage -ne 'begin' -or $Baseline)) { throw 'handover requires begin without baseline' }
function Ensure-Dir([string]$Path) {
    if (-not (Test-Path $Path)) {
        New-Item -ItemType Directory -Path $Path | Out-Null
    }
}

function Get-ReleaseTag {
    if ($Tag -ne "") {
        return $Tag
    }
    return (Get-Date -Format "yyyyMMdd-HHmmss")
}

function Invoke-GoTest {
    # 禁止将外部故障注入或子进程控制参数带进普通构建作业。
    Get-ChildItem Env: | Where-Object { $_.Name -match '^MMO_(MAIL_FAULT_|TEST_CHILD_)' } |
        ForEach-Object { [Environment]::SetEnvironmentVariable($_.Name, $null, 'Process') }
    Write-Host "[cicd] go test -mod=readonly ./..."
    & go test -mod=readonly ./...
    if ($LASTEXITCODE -ne 0) {
        throw "go test failed"
    }
}

function Invoke-GmConsoleBuild {
    $dir = Join-Path $root "web/gm-console"
    if (-not (Test-Path (Join-Path $dir "package.json"))) {
        return
    }
    if (-not (Get-Command npm -ErrorAction SilentlyContinue)) {
        Write-Warning "[cicd] npm not found; skip gm-console. Docker package stage still builds UI."
        return
    }
    Write-Host "[cicd] npm run build (web/gm-console)..."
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

function Invoke-GoBuild {
    Write-Host "[cicd] go build local binaries..."
    Invoke-GmConsoleBuild
    Ensure-Dir (Join-Path $root "bin")
    $targets = @(
        @{ Name = "db-release"; Path = "cmd/db-release" },
        @{ Name = "db-migrate"; Path = "cmd/db-migrate" },
        @{ Name = "master"; Path = "cmd/master" },
        @{ Name = "login"; Path = "cmd/login" },
        @{ Name = "game"; Path = "cmd/game" },
        @{ Name = "gateway"; Path = "cmd/gateway" },
        @{ Name = "gm"; Path = "cmd/gm" },
        @{ Name = "import-config"; Path = "gameconfig/cmd/import" }
    )
    foreach ($t in $targets) {
        $out = Join-Path $root ("bin/{0}.exe" -f $t.Name)
        & go build -o $out ("./{0}" -f $t.Path)
        if ($LASTEXITCODE -ne 0) {
            throw "go build failed: $($t.Path)"
        }
    }
}

function Invoke-Package([string]$releaseTag) {
    $fullTag = "{0}:{1}" -f $imageName, $releaseTag
    Write-Host "[cicd] docker build -t $fullTag . (includes Node UI stage)"
    & docker build -t $fullTag .
    if ($LASTEXITCODE -ne 0) {
        throw "docker build failed"
    }

}

# 目录固定，禁止用 profile 或脚本参数提供任意 Docker 运行选项。
function Get-InputFile([string]$Name) {
    $file = Join-Path $BundleDir $Name
    if (-not (Test-Path -LiteralPath $file -PathType Leaf)) { throw "missing release input $Name" }
    return (Resolve-Path -LiteralPath $file).Path
}

function Read-ReleaseInput([string]$Name) {
    try { return ([IO.File]::ReadAllText((Get-InputFile $Name)) | ConvertFrom-Json -ErrorAction Stop) }
    catch { throw "invalid release input $Name" }
}

# 进入候选镜像前先核准不可变 ID。发布单和制品签核必须由受信作业生成并只读保管。
function Assert-Artifact {
    if ((Get-FileHash -LiteralPath (Get-InputFile 'artifact.json') -Algorithm SHA256).Hash.ToLowerInvariant() -cne $artifactHash) { throw 'artifact changed' }
    $image = & docker image inspect --format '{{.Id}}' "${imageName}:$Tag"
    if ($LASTEXITCODE -ne 0 -or $image -cne "sha256:$($approval.image_sha256)" -or
        $image -cnotmatch '^sha256:[0-9a-f]{64}$' -or $approval.compatible -isnot [bool] -or
        -not $approval.compatible -or $approval.schema_mode -cne 'versioned' -or
        $approval.mode -cne $Mode -or $approval.release_id -cne $plan.release_id -or
        $plan.env -cne $env:MMO_DEPLOY_ENV -or
        $approval.release_sha256 -cne (Get-FileHash -LiteralPath $env:MMO_RELEASE_FILE -Algorithm SHA256).Hash.ToLowerInvariant()) {
        throw "unapproved image or release"
    }
}

# 每个动作只挂载本次需要的独立文件。只读检查、冒烟确认、应用回退均无迁移或导入凭证。
function Invoke-DatabaseGate([string]$Action) {
    Assert-Artifact
    $files = @('release.json','artifact.json','player-check.json','config-check.json')
    $options = @($Action, "-mode=$Mode", "-image-tag=$Tag", "-image-sha256=$($approval.image_sha256)",
        '-release-file=/job/release.json','-artifact=/job/artifact.json','-state-dir=/state',
        '-player-profile=/job/player-check.json','-config-profile=/job/config-check.json')
    if ($Baseline) { $options += "-baseline=$Baseline" }
    if ($plan.content.import) { $options += '-data-dir=/app/gameconfig/gen/data' }
    if ($Handover) {
        if ($Action -ne 'begin' -or $plan.content.import) { throw 'handover forbids import' }
        Assert-StackStopped
        $files += 'handover.json'
        $options += '-handover=/job/handover.json'
    }
    if ($Action -eq 'apply') {
        $files += 'window.json'
        $options += '-evidence=/job/window.json'
        if ($Mode -eq 'deploy') {
            $files += @('player-write.json','config-write.json')
            $options += @('-player-write=/job/player-write.json','-config-write=/job/config-write.json')
            if ($plan.content.import) {
                $files += 'import.json'
                $options += '-import-profile=/job/import.json'
            }
        }
    }
    if ($Action -eq 'finish') { $options += '-smoke-passed' }
    $dockerArgs = @('run','--rm','--pull=never','-e','MMO_DEPLOY_ENV')
    if ($Action -ne 'preflight') { $dockerArgs += @('--mount',"type=bind,source=$StateDir,target=/state") }
    foreach ($file in $files) {
        $source = Get-InputFile $file
        $dockerArgs += @('--mount',"type=bind,source=$source,target=/job/$file,readonly")
    }
    $dockerArgs += @('--entrypoint','/app/db-release',"sha256:$($approval.image_sha256)")
    if ($Action -eq 'finish') { Assert-StackIdentity }
    $raw = & docker @dockerArgs @options
    if ($LASTEXITCODE -ne 0) {
        Write-Host $raw
        throw "database gate failed at $Action, keep maintenance"
    }
    try { $result = $raw | ConvertFrom-Json -ErrorAction Stop } catch { throw "invalid database gate response" }
    if ($result.code -ne 0 -or
        ($Action -in @('apply','finish') -and ($result.player_version -ne $plan.player.version -or $result.config_version -ne $plan.config.version)) -or
        ($Action -eq 'apply' -and ($result.ready -ne $true -or $result.stage -ne 'ready')) -or
        ($Action -eq 'finish' -and $result.stage -ne 'finished')) { throw "database gate incomplete" }
    Write-Host "[cicd] database gate $Action passed"
}

# 独立节点文件阻止登录、网关、入口和 master 获得额外的数据库凭证。
function Assert-NodeProfiles {
    foreach ($role in 'master','gate-entry','login','gateway','game','gm') {
        $node = Read-ReleaseInput "nodes/$role.json"
        if ($node.include) { throw "profile includes are not permitted" }
        if ($role -in 'master','gate-entry') {
            if ($node.mysql -or $node.redis) { throw "unexpected credentials for $role" }
        } elseif ($node.env -cne $plan.env -or $node.mysql.schema_mode -cne 'versioned' -or
            -not $node.mysql.dsn -or -not $node.redis.address -or
            ([bool]$node.mysql.config_dsn -ne ($role -in 'game','gm'))) { throw "invalid node profile $role" }
    }
    & docker compose config --quiet
    if ($LASTEXITCODE -ne 0) { throw 'compose validation failed' }
}

# 包括旧栈和压测进程，核对同项目是否仍有运行中的容器。外部写入者由维护人员另行排空。
function Assert-StackStopped {
    $running = & docker ps -q --filter "label=com.docker.compose.project=$env:COMPOSE_PROJECT_NAME"
    if ($LASTEXITCODE -ne 0 -or $running) { throw 'stop and back up the previous stack before apply' }
}

function Start-ApprovedRelease {
    Assert-NodeProfiles
    Assert-StackStopped
    Invoke-DatabaseGate 'apply'
    Assert-Artifact
    Assert-WindowOwner -RequireReady
    & docker compose up -d --no-build --pull never @services
    if ($LASTEXITCODE -ne 0) { throw 'startup failed, keep maintenance' }
    Invoke-Smoke
    Write-Host '[cicd] keep traffic closed until business checks and finish'
}

# 日志中的作业指纹与 db-release 计算口径一致。容器标签只作身份核验，不传递凭证。
function Get-TextDigest([string]$Value) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try { $bytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($Value)) }
    finally { $sha.Dispose() }
    return [BitConverter]::ToString($bytes).Replace('-','').ToLowerInvariant()
}

function Assert-WindowOwner([switch]$RequireReady) {
    $name = (Get-TextDigest $env:MMO_DEPLOY_ENV) + '.json'
    $journal = [IO.File]::ReadAllText((Join-Path $StateDir $name)) | ConvertFrom-Json -ErrorAction Stop
    $active = [string]$journal.Active
    if (-not $active -or $active -cne $plan.release_id -or $journal.Env -cne $plan.env) { throw 'not the active release' }
    $entry = $journal.Runs.$active
    $fp = Get-TextDigest "$artifactHash|$Baseline|$Tag"
    if ($entry.Fingerprint -cne $fp -or $entry.Release -cne $approval.release_sha256 -or
        $entry.Image -cne $approval.image_sha256 -or $entry.Tag -cne $Tag -or
        $entry.Mode -cne $Mode -or $entry.Finished -isnot [bool] -or $entry.Finished -or $entry.Successor) {
        throw 'wrong release owner'
    }
    if ($RequireReady -and ($entry.Ready -isnot [bool] -or -not $entry.Ready -or $entry.Stage -cne 'ready' -or
        $entry.Evidence -cnotmatch '^[0-9a-f]{64}$' -or $entry.Player -ne $plan.player.version -or
        $entry.Config -ne $plan.config.version)) { throw 'release is not ready' }
}

# 只检查 Docker 返回的 ID、镜像和标签，禁止将包含环境变量的原始 inspect 结果写入日志。
function Assert-StackIdentity {
    Assert-Artifact
    Assert-WindowOwner -RequireReady
    $natsId = & docker image inspect --format '{{.Id}}' $natsImage
    if ($LASTEXITCODE -ne 0 -or $natsId -cnotmatch '^sha256:[a-f0-9]{64}$') { throw 'missing approved NATS image' }
    foreach ($role in $services) {
        $ids = @(& docker compose ps -q $role)
        if ($LASTEXITCODE -ne 0 -or $ids.Count -ne 1 -or $ids[0] -cnotmatch '^[a-f0-9]{12,64}$') { throw "missing or ambiguous $role" }
        $id = $ids[0]
        $actual = & docker inspect --type container --format '{{.Image}}|{{.State.Running}}|{{json .Config.Labels}}' $id
        if ($LASTEXITCODE -ne 0 -or -not $actual) { throw "cannot inspect $role" }
        $parts = $actual -split '\|',3
        $expected = if ($role -eq 'nats') { $natsId } else { "sha256:$($approval.image_sha256)" }
        if ($parts.Count -ne 3 -or $parts[0] -cne $expected -or $parts[1] -cne 'true') { throw "wrong image or state $role" }
        $labels = $parts[2] | ConvertFrom-Json -ErrorAction Stop
        if ($labels.'com.docker.compose.project' -cne $env:COMPOSE_PROJECT_NAME -or
            $labels.'com.docker.compose.service' -cne $role -or $labels.'io.mmo.environment' -cne $plan.env -or
            $labels.'io.mmo.release-id' -cne $plan.release_id -or $labels.'io.mmo.release-sha256' -cne $approval.release_sha256) {
            throw "wrong live release $role"
        }
        # 六个数据库使用者还必须核对实际挂载文件。master、gate-entry 和 NATS 不挂载发布单。
        if ($role -notin 'nats','master','gate-entry') {
            $sum = & docker exec $id sha256sum /app/release.json
            if ($LASTEXITCODE -ne 0 -or $sum -cne "$($approval.release_sha256)  /app/release.json") { throw "wrong release file $role" }
        }
        if ($role -eq 'gm') {
            $raw = & docker inspect --type container --format '{{json .NetworkSettings.Ports}}' $id
            if ($LASTEXITCODE -ne 0) { throw 'cannot verify GM endpoint' }
            $ports = $raw | ConvertFrom-Json -ErrorAction Stop
            $bindings = @($ports.'9080/tcp')
            if ($bindings.Count -ne 1 -or $bindings[0].HostIp -cne '127.0.0.1' -or
                $bindings[0].HostPort -cne [string]$GMPort) { throw 'wrong GM loopback binding' }
        }
    }
    Assert-WindowOwner -RequireReady
}

# 独立冒烟与发布共用入口。任何附带令牌的请求都先重新核验接收方，禁止重定向和代理转发。
function Invoke-Smoke {
    Assert-StackIdentity
    $api = "http://127.0.0.1:$GMPort/gm"
    $health = $null
    $gateway = $false
    $httpOptions = @{TimeoutSec=10; MaximumRedirection=0; ErrorAction='Stop'}
    $oldProxy = [Net.WebRequest]::DefaultWebProxy
    try {
        [Net.WebRequest]::DefaultWebProxy = $null
        if ($PSVersionTable.PSVersion.Major -ge 6) { $httpOptions['NoProxy']=$true }
        for ($attempt=0; $attempt -lt 30; $attempt++) {
            $client = [Net.Sockets.TcpClient]::new()
            try {
                $client.Connect('127.0.0.1',10100)
                $gateway = $true
                $health = Invoke-RestMethod @httpOptions -Uri "$api/health" -Method Get
                if ($health.code -eq 0 -and $health.natsConnected -eq $true) { break }
            } catch { $health=$null }
            finally { $client.Dispose() }
            Start-Sleep -Seconds 2
        }
        if (-not $gateway -or $health.code -ne 0 -or $health.natsConnected -ne $true) { throw 'GM or gateway unavailable' }
        Assert-StackIdentity
        $headers = @{ 'X-GM-Token'=$env:GM_HTTP_TOKEN }
        try { $reload = Invoke-RestMethod @httpOptions -Method Post -Uri "$api/config/reload" -Headers $headers -Body '{"tableName":""}' -ContentType 'application/json' }
        catch { throw 'GM reload failed' }
        Assert-StackIdentity
        try { $catalog = Invoke-RestMethod @httpOptions -Method Get -Uri "$api/config/catalog" -Headers $headers }
        catch { throw 'GM catalog failed' }
        if ($reload.code -ne 0 -or $catalog.code -ne 0 -or [string]$reload.version -cne [string]$plan.content.after.version) {
            throw 'live configuration does not match release'
        }
    } finally { [Net.WebRequest]::DefaultWebProxy = $oldProxy }
}

if ($Tag -and $Tag -cnotmatch '^[a-zA-Z0-9_][a-zA-Z0-9_.-]{0,127}$') { throw 'invalid image tag' }
switch ($Stage) {
    'test' { Invoke-GoTest; return }
    'build' { Invoke-GoBuild; return }
    'package' { Invoke-Package (Get-ReleaseTag); return }
}
if (-not $Tag -or -not $env:MMO_DEPLOY_ENV -or -not $BundleDir -or -not $StateDir) {
    throw 'require Tag, BundleDir, StateDir, MMO_DEPLOY_ENV'
}
$BundleDir = (Resolve-Path -LiteralPath $BundleDir).Path
$StateDir = (Resolve-Path -LiteralPath $StateDir).Path
if (-not (Test-Path -LiteralPath $StateDir -PathType Container) -or $BundleDir -eq $StateDir -or
    $StateDir.Contains(',') -or $BundleDir.Contains(',')) { throw 'use separate dedicated job and state directories' }
$env:COMPOSE_DISABLE_ENV_FILE='1'
$env:COMPOSE_FILE=Join-Path $root 'docker-compose.yml'
$env:COMPOSE_PROJECT_NAME='mmo-server'
# 候选标签仅用于核准。Compose 直接使用签核的内容 ID。
$env:GM_HTTP_PORT="$GMPort"
$env:MMO_PROFILE_DIR=Join-Path $BundleDir 'nodes'
$env:MMO_RELEASE_FILE=Get-InputFile 'release.json'
$plan=Read-ReleaseInput 'release.json'
$artifactHash=(Get-FileHash -LiteralPath (Get-InputFile 'artifact.json') -Algorithm SHA256).Hash.ToLowerInvariant()
$approval=Read-ReleaseInput 'artifact.json'
$env:MMO_IMAGE_SHA256 = $approval.image_sha256
$env:MMO_RELEASE_ID = $plan.release_id
$env:MMO_RELEASE_SHA256 = $approval.release_sha256
if ($Stage -eq 'rollback') { $Mode='rollback' }
if ($Stage -in 'deploy','release' -and $Mode -ne 'deploy') { throw 'use rollback for approved application-only rollback' }
Assert-Artifact
if ($Stage -eq 'preflight') { Invoke-DatabaseGate $Stage; return }
if ($Stage -ne 'begin' -and -not $env:GM_HTTP_TOKEN) { throw 'missing GM_HTTP_TOKEN' }
# 保护同一作业内从 apply 到启动的间隙。跨命令、崩溃后的互斥由 db-release 的环境日志负责。
$guard=[IO.File]::Open((Join-Path $StateDir 'compose.lock'),'OpenOrCreate','ReadWrite','None')
try {
    switch ($Stage) {
        'begin' { Invoke-DatabaseGate 'begin' }
        'down' { Assert-WindowOwner; & docker compose down; if ($LASTEXITCODE -ne 0) { throw 'down failed' } }
        'smoke' { Invoke-Smoke }
        'finish' {
            if (-not $BusinessSmokePassed) { throw 'confirm login, disconnect, bag and reward smoke before finish' }
            Invoke-Smoke
            Invoke-DatabaseGate 'finish'
            Write-Host '[cicd] successful release recorded in the environment journal'
        }
        default { Start-ApprovedRelease }
    }
} finally { $guard.Dispose() }
