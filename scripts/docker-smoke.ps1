# 与发布时复用完全相同的身份、端口、版本和目录核验，不允许绕过维护窗口直接发送令牌。
param(
    [Parameter(Mandatory=$true)][string]$Tag,
    [Parameter(Mandatory=$true)][string]$BundleDir,
    [Parameter(Mandatory=$true)][string]$StateDir,
    [ValidateSet("deploy","rollback")][string]$Mode = "deploy",
    [ValidateSet("player","config","both")][string]$Baseline,
    [ValidateRange(1,65535)][int]$GMPort = 19080
)
$ErrorActionPreference = 'Stop'
& (Join-Path $PSScriptRoot 'cicd.ps1') -Stage smoke @PSBoundParameters
