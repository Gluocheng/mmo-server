# 仅解析当前 Compose 的 x-app.image 字段，真实模板变更必须能影响标签换绑测试。
# 不执行 Compose，不展开其他字段，不读取 .env。
function Get-AppImageTemplate {
    $yaml = [IO.File]::ReadAllText((Join-Path $root 'docker-compose.yml'))
    $app = [regex]::Match($yaml, '(?m)^x-app:[^\n]*(?:\n[ \t]+[^\n]*)*')
    $image = [regex]::Match($app.Value, '(?m)^\s+image:\s*(?<value>[^#\r\n]+)')
    if (!$image.Success) { throw '无法识别应用镜像模板' }
    return $image.Groups['value'].Value.Trim().Trim('"',"'")
}

# 复现 db-release 的文件命名和签核摘要，不引用现成 profile、凭证或发布记录。
function Get-TextDigest([string]$Text) {
    $bytes = [Text.Encoding]::UTF8.GetBytes($Text)
    return [Convert]::ToHexString([Security.Cryptography.SHA256]::HashData($bytes)).ToLowerInvariant()
}

# 逐例创建独立发布目录。旧栈故意与新栈共用镜像 ID 与配置版本，只变更发布归属。
function New-Fixture([string]$Scenario, [string]$Stage) {
    $dir = Join-Path $work.FullName "$Stage-$Scenario"
    $bundle = Join-Path $dir 'bundle'
    $state = Join-Path $dir 'state'
    $null = New-Item -ItemType Directory -Path "$bundle/nodes",$state
    $id = 'release-2'
    $tag = 'candidate'
    $mode = if ($Stage -eq 'rollback') { 'rollback' } else { 'deploy' }
    foreach ($item in Get-ChildItem Env:) {
        if ($item.Name -match '^(MMO_|GM_|COMPOSE_)') { [Environment]::SetEnvironmentVariable($item.Name,$null,'Process') }
    }
    $env:MMO_DEPLOY_ENV = 'isolated-test'
    $env:GM_HTTP_TOKEN = [guid]::NewGuid().ToString('N')
    $env:COMPOSE_PROFILES = if ($Scenario -eq 'load') { 'load' } else { $null }
    $image = 'a' * 64
    $plan = @{
        env = $env:MMO_DEPLOY_ENV; release_id = $id
        player = @{version=2}; config = @{version=1}
        content = @{import=$false; after=@{version=9}}
    } | ConvertTo-Json -Depth 5 -Compress
    $digest = Get-TextDigest $plan
    $artifact = @{
        image_sha256=$image; release_sha256=$digest; schema_mode='versioned'
        compatible=$true; release_id=$id; mode=$mode
    } | ConvertTo-Json -Compress
    [IO.File]::WriteAllText("$bundle/release.json", $plan)
    [IO.File]::WriteAllText("$bundle/artifact.json", $artifact)
    foreach ($name in 'player-check','config-check','player-write','config-write','window') {
        [IO.File]::WriteAllText("$bundle/$name.json", '{}')
    }
    foreach ($role in 'master','gate-entry','login','gateway','game','gm') {
        $node = @{env=$env:MMO_DEPLOY_ENV}
        if ($role -notin 'master','gate-entry') {
            $node.mysql = @{schema_mode='versioned'; dsn='invalid-player'}
            $node.redis = @{address='invalid-redis'}
            if ($role -in 'game','gm') { $node.mysql.config_dsn = 'invalid-config' }
        }
        [IO.File]::WriteAllText("$bundle/nodes/$role.json", ($node | ConvertTo-Json))
    }
    $active = if ($Scenario -eq 'other-release') { 'release-1' } else { $id }
    $ready = $Stage -in 'smoke','finish','standalone' -and $Scenario -ne 'not-ready'
    $entry = @{
        Release=$digest; Image=$image; Tag=$tag; Mode=$mode; Ready=$ready; Finished=$false
        Stage=if ($ready) {'ready'} else {'checking'}
        Evidence=('e' * 64); Player=2; Config=1
        Fingerprint=Get-TextDigest "$(Get-TextDigest $artifact)||$tag"
    }
    if ($Scenario -eq 'changed-plan') { $entry.Release = 'c' * 64 }
    $book = @{Env=$env:MMO_DEPLOY_ENV; Active=$active; Runs=@{$active=$entry}}
    $file = Join-Path $state "$(Get-TextDigest $env:MMO_DEPLOY_ENV).json"
    [IO.File]::WriteAllText($file, ($book | ConvertTo-Json -Depth 5))
    return @{
        Nats='sha256:' + ('d' * 64); ImageTemplate=$imageTemplate
        Scenario=$Scenario; Image="sha256:$image"; Tag=$tag; Mode=$mode
        Port=29184; ActualPort=if ($Scenario -eq 'wrong-port') {29185} else {29184}
        Bundle=$bundle; State=$state; Book=$book; File=$file; Entry=$entry
        ReleaseID=$id; Digest=$digest; Smoke=$smoke
        Roles=@('nats','master','login','login2','game','gateway','gateway2','gate-entry','gm')
        Events=[Collections.Generic.List[string]]::new()
        Faults=[Collections.Generic.List[string]]::new()
    }
}
