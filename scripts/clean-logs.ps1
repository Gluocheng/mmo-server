# 清理本机开发服日志。默认只预览，-KeepDays 按最后写入时间保留最近 N × 24 小时。
# 仓库根目录预览：powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\clean-logs.ps1
# 保留近 7 天：powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\clean-logs.ps1 -KeepDays 7 -Apply
# 在 scripts 目录清理所有符合条件的日志：.\clean-logs.ps1 -Apply
param(
    [switch]$Apply,
    [ValidateRange(0, 2147483647)]
    [int]$KeepDays = 0
)

$ErrorActionPreference = 'Stop'
$logDir = Join-Path (Split-Path -Parent $PSScriptRoot) 'logs'
$action = if ($Apply) { '已删除' } else { '预览，待删除' }
$now = [DateTime]::UtcNow
$count = $skipped = 0
$bytes = $skippedBytes = 0L

# 仅匹配顶层节点日志，兼容旧文件、stderr、按天切分的文件和 Cherry 追加的数字序号。
$pattern = '^(master|game|gm|(gate|login)(-[0-9]+)?)(\.stderr|_(?<date>[0-9]{4}-[0-9]{2}-[0-9]{2}))?\.log(\.[0-9]+)?$'
Write-Host "日志目录 $logDir（保留天数 $KeepDays）"
if (-not (Test-Path -LiteralPath $logDir)) {
    Write-Host '日志目录不存在，无需清理。'
} elseif ((Get-Item -LiteralPath $logDir -Force).Attributes -band [IO.FileAttributes]::ReparsePoint) {
    Write-Warning '日志目录是链接或重解析点，已跳过整个目录。'
} elseif (-not (Test-Path -LiteralPath $logDir -PathType Container)) {
    Write-Warning 'logs 不是目录，已跳过。'
} else {
    foreach ($file in Get-ChildItem -LiteralPath $logDir -File -Force) {
        if ($file.Name -notmatch $pattern) { continue }
        # 无效日期不属于服务日志。日期只用于识别文件，保留期仍按最后写入时间计算。
        $date = [DateTime]::MinValue
        if ($Matches['date'] -and -not [DateTime]::TryParseExact(
            $Matches['date'], 'yyyy-MM-dd', [Globalization.CultureInfo]::InvariantCulture, 'None', [ref]$date
        )) { continue }

        $size = $file.Length
        $reason = $null
        try {
            if (($file.Attributes -band [IO.FileAttributes]::ReparsePoint) -or $file.LinkType) {
                $reason = '链接或重解析点'
            } elseif ($file.IsReadOnly) {
                $reason = '只读'
            } else {
                # 只共享删除权限，已有读写者会使打开失败。删除前不释放句柄，避免误删刚被打开的日志。
                $handle = [IO.File]::Open($file.FullName, 'Open', 'Read', 'Delete')
                try {
                    # 枚举后文件可能又被写入，按打开时的大小和最后写入时间判断。
                    $size = $handle.Length
                    $file.Refresh()
                    if ($KeepDays -gt 0 -and ($now - $file.LastWriteTimeUtc).TotalDays -lt $KeepDays) {
                        $reason = '保留期内'
                    } elseif ($Apply) {
                        [IO.File]::Delete($file.FullName)
                    }
                } finally {
                    $handle.Dispose()
                }
            }
        } catch {
            $reason = "占用或访问失败，$($_.Exception.GetBaseException().Message)"
        }

        if ($reason) {
            $skipped++
            $skippedBytes += $size
            Write-Host "[跳过] $($file.Name)（$reason）"
        } else {
            $count++
            $bytes += $size
            Write-Host "[$action] $($file.Name)（$size 字节）"
        }
    }
}
Write-Host "$action $count 个（$bytes 字节），跳过 $skipped 个（$skippedBytes 字节）。"
