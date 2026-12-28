# 此文件只在空白会话中装入。记录不受支持的调用，避免被生产脚本的 catch 掩盖。
function Stop-Unsupported([string]$Operation) {
    $fixture.Faults.Add($Operation)
    throw "替身不支持 $Operation"
}

# 模拟发布器提交检查点与返回 JSON。读操作及仅回退应用不应挂载写凭证。
function Invoke-FakeGate([string[]]$Words) {
    $i = [array]::IndexOf($Words, '/app/db-release')
    $action = $Words[$i+2]
    if ($i -lt 0 -or $Words[$i+1] -cne $fixture.Image -or $action -notin 'apply','finish') {
        Stop-Unsupported '发布器入口或镜像'
    }
    $fixture.Events.Add($action)
    if (($fixture.Mode -eq 'rollback' -or $action -eq 'finish') -and
        ($Words -match '(player-write|config-write|import-profile|import\.json)')) {
        Stop-Unsupported '只读作业使用写凭证'
    }
    $report = @{code=0; player_version=2; config_version=1; ready=$false; stage='finished'}
    if ($action -eq 'apply') {
        $report.stage = 'ready'
        $report.ready = $fixture.Scenario -ne 'apply-not-ready'
        if ($fixture.Scenario -eq 'partial') { $report.config_version = 0 }
        # 让返回值反例独立于磁盘上的 Ready，验证脚本同时要求两条证据。
        if ($fixture.Scenario -eq 'stale-journal') { return ($report | ConvertTo-Json -Compress) }
        $fixture.Entry.Ready = $true
        $fixture.Entry.Stage = 'ready'
        [IO.File]::WriteAllText($fixture.File, ($fixture.Book | ConvertTo-Json -Depth 5))
    }
    return ($report | ConvertTo-Json -Compress)
}

# 返回容器的镜像、归属和端口。针对单个副本注入故障，不能只检查第一台或只比较镜像。
function Read-FakeContainer([string]$ID, [string]$Format) {
    $role = $fixture.Roles[[Convert]::ToInt32($ID,16)-1]
    if (!$role) { Stop-Unsupported '未知容器' }
    if ($Format -like '*NetworkSettings.Ports*') {
        $fixture.Events.Add('port')
        $port = @{HostIp='127.0.0.1'; HostPort=[string]$fixture.ActualPort}
        return (@{'9080/tcp'=@($port)} | ConvertTo-Json -Depth 4 -Compress)
    }
    $image = if ($role -eq 'nats') { $fixture.Nats } else { $fixture.Image }
    $labels = @{
        'com.docker.compose.project'='mmo-server'; 'com.docker.compose.service'=$role
        'io.mmo.environment'=$fixture.Book.Env; 'io.mmo.release-id'=$fixture.ReleaseID
        'io.mmo.release-sha256'=$fixture.Digest
    }
    if ($role -eq 'gateway2') {
        if ($fixture.Scenario -eq 'old-stack') { $labels['io.mmo.release-id'] = 'release-1' }
        if ($fixture.Scenario -eq 'wrong-image') { $image = 'sha256:' + ('b' * 64) }
    }
    if ($Format -like '*Config.Labels*') { return "$image|true|$($labels | ConvertTo-Json -Compress)" }
    if ($Format -eq '{{.Image}} {{.State.Running}}') { return "$image true" }
    Stop-Unsupported '容器检查格式'
}

# 模拟 Docker CLI，只实现所需的只读查询、发布器及内存中的启动效果，绝不转发未知参数。
function docker {
    $global:LASTEXITCODE = 0
    switch ($args[0]) {
        'image' {
            if ($args[1] -ne 'inspect') { Stop-Unsupported '镜像操作' }
            if ($args[-1] -like 'nats@sha256:*') { return $fixture.Nats }
            $fixture.Events.Add('image')
            return $fixture.Image
        }
        'run' { return Invoke-FakeGate $args }
        'ps' { return }
        'compose' {
            switch ($args[1]) {
                'config' { return }
                'ps' {
                    if ($args -contains '--status') { return }
                    $index = [array]::IndexOf($fixture.Roles,$args[-1])
                    if ($index -lt 0) { Stop-Unsupported '未知服务' }
                    return ($index+1).ToString('x12')
                }
                'up' {
                    $fixture.Events.Add('up')
                    $selected = @($args | Where-Object { $_ -in $fixture.Roles })
                    if ('loadtest' -in $args -or (!$selected.Count -and 'load' -in ($env:COMPOSE_PROFILES -split ','))) {
                        $fixture.Events.Add('loadtest')
                    }
                    # 模拟最后一次验标签后、Compose 解析镜像时标签指向另一内容。
                    $image = $fixture.ImageTemplate -replace '\$\{MMO_IMAGE_SHA256(:\?[^}]*)?\}', $env:MMO_IMAGE_SHA256
                    $image = $image -replace '\$\{MMO_IMAGE(:\?[^}]*)?\}', $env:MMO_IMAGE
                    if (!$image -or $image -eq 'sha256:') { Stop-Unsupported '缺少镜像变量' }
                    if ($fixture.Scenario -eq 'retag' -and $image -cne $fixture.Image) {
                        $fixture.Events.Add('unapproved-start')
                    }
                    return
                }
            }
        }
        'inspect' { return Read-FakeContainer $args[-1] $args[-2] }
        'exec' {
            if ($args[2] -ne 'sha256sum' -or $args[3] -ne '/app/release.json') { Stop-Unsupported '容器内命令' }
            $digest = if ($fixture.Scenario -eq 'stale-mount') { 'b' * 64 } else { $fixture.Digest }
            return "$digest  /app/release.json"
        }
    }
    Stop-Unsupported '未知 Docker 操作'
}

# 先记请求再回复，即使调用方吞掉错误，反例也能检查是否提前探测或发出令牌。
function Invoke-RestMethod {
    param([uri]$Uri, $Method, $Headers, $Body, $ContentType, $TimeoutSec, $MaximumRedirection, [switch]$NoProxy)
    $path = $Uri.AbsolutePath
    $fixture.Events.Add("http-$($path.Split('/')[-1])")
    if ($Uri.Host -ne '127.0.0.1' -or $Uri.Port -ne $fixture.Port) { Stop-Unsupported '错误的请求目标' }
    if ($path -ne '/gm/health' -and $Headers['X-GM-Token'] -cne $env:GM_HTTP_TOKEN) { Stop-Unsupported '缺少测试令牌' }
    switch ("$Method $path") {
        'Get /gm/health' {
            # 第一次健康检查合法，随后端口归属变化。带令牌的热更、目录请求需要重新检查。
            if ($fixture.Scenario -eq 'port-switched') { $fixture.ActualPort++ }
            return @{code=0; natsConnected=$true}
        }
        'Post /gm/config/reload' { return @{code=0; version=if ($fixture.Scenario -eq 'bad-version') {'8'} else {'9'}} }
        'Get /gm/config/catalog' { return @{code=0} }
    }
    Stop-Unsupported '未知 GM 操作'
}
