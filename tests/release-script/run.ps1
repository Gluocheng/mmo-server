#requires -Version 7.4
using namespace System.Management.Automation.Runspaces

# 在仓库根运行 pwsh -NoProfile -NonInteractive -File ./tests/release-script/run.ps1
# 仅测试脚本编排。Docker、db-release、端口探测与 GM 都由内存替身回答。
$ErrorActionPreference = 'Stop'
$root = (Resolve-Path -LiteralPath (Join-Path $PSScriptRoot '../..')).Path
. (Join-Path $PSScriptRoot 'fixture.ps1')

# 仅在临时副本把直接访问网络的 .NET 类型换成记录调用的对象，保留原调用点及分支。
# 按语法树定位类型，不改注释或业务字符串。若出现新类型必须先人工确认隔离边界。
function Copy-OfflineScript([string]$Name, [string]$Target) {
    $source = [IO.File]::ReadAllText((Join-Path $root "scripts/$Name"))
    $ast = [System.Management.Automation.Language.Parser]::ParseInput($source,[ref]$null,[ref]$null)
    $types = $ast.FindAll({ param($n) $n -is [System.Management.Automation.Language.TypeExpressionAst] },$true)
    foreach ($type in ($types | Sort-Object { $_.Extent.StartOffset } -Descending)) {
        $label = $type.TypeName.FullName
        if ($label -in 'Environment','IO.File','Text.Encoding','BitConverter','Security.Cryptography.SHA256','bool') { continue }
        if ($label -notin 'Net.Sockets.TcpClient','Net.WebRequest') { throw "未审查的静态类型 $label" }
        $pos = $type.Extent
        $source = $source.Remove($pos.StartOffset,$pos.EndOffset-$pos.StartOffset).Insert($pos.StartOffset,'[OfflineNetwork]')
    }
    $source += @"

class OfflineNetwork {
    static [object] `$DefaultWebProxy
    [void] Connect([string]`$Address, [int]`$Port) {
        `$global:fixture.Events.Add('probe')
        if (`$Address -ne '127.0.0.1' -or `$Port -ne 10100) { `$global:fixture.Faults.Add('网关地址错误') }
    }
    [void] Dispose() {}
}
"@
    [IO.File]::WriteAllText($Target,$source)
}

# 从空白会话开始。没有 Application 条目、网络命令、模块自动加载或任意脚本执行权限。
function New-OfflineSession($Fixture) {
    $iss = [InitialSessionState]::Create()
    $iss.LanguageMode = 'FullLanguage'
    $iss.ThrowOnRunspaceOpenError = $true
    foreach ($name in 'Environment','FileSystem') {
        $type = $ExecutionContext.SessionState.Provider.GetOne($name).ImplementingType
        $iss.Providers.Add([SessionStateProviderEntry]::new($name, $type, $null))
    }
    foreach ($name in 'ConvertFrom-Json','ConvertTo-Json','Get-FileHash','Join-Path','Resolve-Path',
        'Set-Location','Split-Path','Test-Path','Write-Host','Out-Null','Where-Object','ForEach-Object') {
        $cmd = Get-Command -CommandType Cmdlet -Name $name
        $iss.Commands.Add([SessionStateCmdletEntry]::new($name, $cmd.ImplementingType, $null))
    }
    foreach ($path in $scriptFile,$smoke) { $iss.Commands.Add([SessionStateScriptEntry]::new($path)) }
    $iss.Variables.Add([SessionStateVariableEntry]::new('PSModuleAutoLoadingPreference','None',''))
    $iss.Variables.Add([SessionStateVariableEntry]::new('fixture',$Fixture,''))
    return [PowerShell]::Create($iss)
}

# 只判定被测脚本的行为。替身不认识的命令、缺失的依赖都不能算正确拒绝。
function Test-Stage([string]$Scenario, [string]$Stage) {
    $f = New-Fixture $Scenario $Stage
    $ps = New-OfflineSession $f
    $params = @{
        Stage=$Stage; Tag=$f.Tag; BundleDir=$f.Bundle; StateDir=$f.State
        GMPort=$f.Port; BusinessSmokePassed=($Stage -eq 'finish')
    }
    $entry = $scriptFile
    if ($Stage -eq 'standalone') {
        $entry = $smoke
        $params.Remove('Stage')
        $params.Remove('BusinessSmokePassed')
    }
    $failure = $null
    try {
        $null = $ps.AddScript($doubles).Invoke()
        if ($ps.HadErrors) { throw '替身初始化失败' }
        $ps.Commands.Clear()
        $null = $ps.AddCommand($entry).AddParameters($params)
        try { $null = $ps.Invoke() }
        catch { $failure = $_.Exception.InnerException }
        if ($ps.Streams.Error.Count) { throw $ps.Streams.Error[0] }
    } finally {
        $ps.Dispose()
    }
    $events = $f.Events
    $trace = $events -join ' '
    if ($f.Faults.Count) { throw ($f.Faults -join ', ') }
    if ($failure -and !$failure.WasThrownFromThrowStatement) { throw $failure }
    if ('image' -notin $events) { throw '未运行制品检查' }
    if ('loadtest' -in $events -or 'unapproved-start' -in $events) { throw "启动了未批准的服务或镜像 [$trace]" }
    if ($Scenario -in 'partial','apply-not-ready','stale-journal','not-ready','other-release','changed-plan','old-stack','stale-mount','wrong-port','wrong-image') {
        if (!$failure -or $events -match '^(up|smoke|probe|http-.+|finish)$') {
            throw "未在启动或首次冒烟请求前拒绝 [$trace]"
        }
        if ($Stage -eq 'deploy' -and 'apply' -notin $events) { throw '未到达双库检查' }
        return
    }
    if ($Scenario -eq 'port-switched') {
        if (!$failure -or 'http-health' -notin $events -or $events -match '^(http-reload|http-catalog|finish)$') {
            throw "端口改变后仍向旧地址发出令牌或登记成功 [$trace]"
        }
        return
    }
    if ($Scenario -eq 'bad-version') {
        if (!$failure -or 'http-reload' -notin $events -or 'finish' -in $events) { throw "热更版本不符仍可能记为成功 [$trace]" }
        return
    }
    if ($failure) { throw $failure }
    if ($trace -notmatch 'port .*probe .*http-health .*http-reload .*http-catalog') { throw "未完成端口、健康、热更和目录检查 [$trace]" }
    if ($Stage -in 'deploy','rollback' -and $trace -notmatch 'apply .*up .*http-reload') { throw "发布顺序不符 [$trace]" }
    if (($Stage -eq 'finish') -ne ('finish' -in $events) -or
        ($Stage -eq 'finish' -and $events.IndexOf('finish') -le $events.IndexOf('http-catalog'))) {
        throw "成功登记时序错误 [$trace]"
    }
}

# 所有用例共用同一份源码快照。临时根没有真实 Compose 配置或可执行程序。
$work = [IO.Directory]::CreateTempSubdirectory('mmo-release-script-')
$saved = @{}
$failures = 0
$isolated = '^(MMO_|GM_|COMPOSE_|DOCKER_|MYSQL|REDIS|NATS|PATH$)'
try {
    foreach ($item in Get-ChildItem Env:) {
        if ($item.Name -match $isolated) {
            $saved[$item.Name] = $item.Value
            [Environment]::SetEnvironmentVariable($item.Name,$null,'Process')
        }
    }
    $env:PATH = $work.FullName
    $scripts = New-Item -ItemType Directory -Path (Join-Path $work.FullName 'scripts')
    $scriptFile = Join-Path $scripts.FullName 'cicd.ps1'
    $smoke = Join-Path $scripts.FullName 'docker-smoke.ps1'
    foreach ($file in $scriptFile,$smoke) {
        $name = [IO.Path]::GetFileName($file)
        Copy-OfflineScript $name $file
        Write-Host "$name SHA256 $((Get-FileHash -LiteralPath (Join-Path $root "scripts/$name")).Hash)"
    }
    $doubles = [IO.File]::ReadAllText((Join-Path $PSScriptRoot 'doubles.ps1'))
    $imageTemplate = Get-AppImageTemplate
    $matrix = [ordered]@{
        deploy=@('ok','partial','apply-not-ready','stale-journal','load','retag')
        rollback=@('ok')
        standalone=@('ok','not-ready','wrong-port')
        smoke=@('ok','not-ready','other-release','changed-plan','old-stack','stale-mount','wrong-port','wrong-image')
        finish=@('ok','not-ready','other-release','changed-plan','old-stack','stale-mount','wrong-port','wrong-image','port-switched','bad-version')
    }
    foreach ($stage in $matrix.Keys) {
        foreach ($scenario in $matrix[$stage]) {
            try {
                Test-Stage $scenario $stage
                Write-Host "PASS $stage/$scenario"
            } catch {
                $failures++
                Write-Host "FAIL $stage/$scenario $($_.Exception.Message)"
            }
        }
    }
} finally {
    foreach ($item in Get-ChildItem Env:) {
        if ($item.Name -match $isolated) { [Environment]::SetEnvironmentVariable($item.Name,$null,'Process') }
    }
    foreach ($name in $saved.Keys) { [Environment]::SetEnvironmentVariable($name,$saved[$name],'Process') }
    # 核对系统临时根、原始绝对路径和目录属性，只清理本次创建的文件。
    $actual = Get-Item -LiteralPath $work.FullName
    if ($actual.FullName -cne $work.FullName -or $actual.Parent.FullName -ne [IO.Path]::TrimEndingDirectorySeparator([IO.Path]::GetTempPath()) -or
        $actual.Name -notlike 'mmo-release-script-*' -or ($actual.Attributes -band [IO.FileAttributes]::ReparsePoint) -or
        (Get-ChildItem -LiteralPath $actual.FullName -Recurse -Force -Attributes ReparsePoint)) { throw '临时目录归属异常' }
    Remove-Item -LiteralPath $actual.FullName -Recurse -Force
}
if ($failures) { throw "$failures 项发布脚本回归失败" }
