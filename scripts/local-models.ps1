#Requires -Version 5.1
<#
.SYNOPSIS
    task-arbiter 本地模型管理 CLI（list/preflight/adopt/release/start/stop/status）。

.DESCRIPTION
    只调用本机 arbiter API；不直接启动模型、不杀进程。
    - start 必须带 grantId（桌面签发的一次性授权）
    - adopt 只登记已在运行的模型为 external holder
    - stop 默认只释放 holder，-StopProcess 才调用模型的 stopScript

.参数说明
    -Action     操作；默认 list
    -Model      模型 id（如 qwen4-abliterated-262k）
    -Context    上下文档位（如 262k/128k/default）
    -GrantId    仅 start 需要
    -StopProcess 仅 stop 使用：同时执行 stopScript
    -BaseUrl    arbiter 地址，默认 http://127.0.0.1:8787

.例子
    .\local-models.ps1 -Action list
    .\local-models.ps1 -Action preflight -Model qwen4-abliterated-262k -Context 262k
    .\local-models.ps1 -Action adopt -Model qwen4-abliterated-262k -Context 262k
    .\local-models.ps1 -Action stop -Model qwen4-abliterated-262k -StopProcess

.退出码
    0 成功；1 HTTP/参数失败
#>
[CmdletBinding()]
param(
    [ValidateSet('list', 'preflight', 'adopt', 'release', 'start', 'stop', 'status')]
    [string]$Action = 'list',
    [string]$Model,
    [string]$Context,
    [string]$GrantId,
    [switch]$StopProcess,
    [string]$BaseUrl = 'http://127.0.0.1:8787'
)

$ErrorActionPreference = 'Stop'
$BaseUrl = $BaseUrl.TrimEnd('/')

function Invoke-Arbiter {
    param([string]$Method, [string]$Path, $Body)
    $params = @{ Uri = ($BaseUrl + $Path); Method = $Method; TimeoutSec = 30 }
    if ($null -ne $Body) {
        $params.ContentType = 'application/json'
        $params.Body = ($Body | ConvertTo-Json -Depth 6 -Compress)
    }
    return Invoke-RestMethod @params
}

function Require-Model {
    if ([string]::IsNullOrWhiteSpace($Model)) { throw '-Model 必填' }
}

try {
    switch ($Action) {
        'list' {
            $r = Invoke-Arbiter GET '/api/local-models' $null
            $r.models | Select-Object id, class, exclusiveGpu, vramPeakGB, ramPeakGB, managed |
                Format-Table -AutoSize | Out-String | Write-Output
        }
        'preflight' {
            Require-Model
            $r = Invoke-Arbiter POST '/api/local-models/preflight' @{ model = $Model; context = $Context }
            $r | ConvertTo-Json -Depth 6 | Write-Output
        }
        'adopt' {
            Require-Model
            $r = Invoke-Arbiter POST '/api/local-models/adopt' @{ model = $Model; context = $Context }
            Write-Output ("adopted: model={0} task={1} lease={2}" -f $r.model, $r.taskId, $r.leaseId)
        }
        'release' {
            Require-Model
            $r = Invoke-Arbiter POST '/api/local-models/release' @{ model = $Model }
            Write-Output ("released: model={0} removed={1}" -f $r.model, $r.removed)
        }
        'start' {
            Require-Model
            if ([string]::IsNullOrWhiteSpace($GrantId)) { throw 'start 必须带 -GrantId（桌面签发的一次性 grant）' }
            $r = Invoke-Arbiter POST '/api/local-models/start' @{ model = $Model; context = $Context; grantId = $GrantId }
            Write-Output ("started: model={0} task={1} lease={2}" -f $r.model, $r.taskId, $r.leaseId)
        }
        'stop' {
            Require-Model
            $r = Invoke-Arbiter POST '/api/local-models/stop' @{ model = $Model; stopProcess = [bool]$StopProcess }
            Write-Output ("stopped: model={0} released={1} stopped={2}" -f $r.model, $r.released, $r.stopped)
        }
        'status' {
            $st = Invoke-Arbiter GET '/api/state' $null
            $tasks = @{}
            foreach ($t in @($st.tasks)) { $tasks[$t.id] = $t }
            $rows = foreach ($l in @($st.leases)) {
                $t = $tasks[$l.taskId]
                if ($null -ne $t -and $t.batchId -like 'local-model:*') {
                    [pscustomobject]@{
                        model = $t.batchId -replace '^local-model:', ''
                        taskId = $t.id
                        leaseId = $l.id
                        status = $t.status
                        vramGB = $t.vramGB
                        expiresAt = $l.expiresAt
                    }
                }
            }
            if (@($rows).Count -eq 0) { Write-Output 'no local-model holders' }
            else { $rows | Format-Table -AutoSize | Out-String | Write-Output }
        }
    }
    exit 0
} catch {
    Write-Error $_.Exception.Message
    exit 1
}
