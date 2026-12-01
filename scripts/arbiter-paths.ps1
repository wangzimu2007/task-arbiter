<#
  arbiter-paths.ps1 —— 路径解析（被其它脚本 dot-source）

  为什么：
    之前 v1 目录（D:\AI\task-arbiter）和仓库目录（E:\task-arbiter-v2）被写进了 7 个脚本。
    换机器、换盘符、或者把仓库克隆到别处就全废。

  解析顺序：环境变量 → 常见候选（按顺序探测特征文件）→ 报错。
  环境变量：
      ARBITER_V1_DIR      v1 的根目录（含 server.py）
      ARBITER_V2_DIR      v2 仓库根目录
      ARBITER_DATA_DIR    v2 的数据目录（默认 <v2>/data）
      ARBITER_LOG_DIR     v2 的日志目录（默认 <v2>/logs）

  用法：
      . "$PSScriptRoot\arbiter-paths.ps1"
      $v1 = Get-V1Dir
      $state = Get-V1StatePath
#>

function Get-RepoRoot {
    if ($env:ARBITER_V2_DIR) { return (Resolve-Path $env:ARBITER_V2_DIR).Path }
    # 本文件在 <repo>\scripts\ 下
    return (Split-Path -Parent $PSScriptRoot)
}

function Get-DataDir {
    if ($env:ARBITER_DATA_DIR) { return $env:ARBITER_DATA_DIR }
    return (Join-Path (Get-RepoRoot) 'data')
}

function Get-LogDir {
    if ($env:ARBITER_LOG_DIR) { return $env:ARBITER_LOG_DIR }
    return (Join-Path (Get-RepoRoot) 'logs')
}

# v1 根目录：找带 server.py 的那个目录
function Get-V1Dir {
    if ($env:ARBITER_V1_DIR) { return (Resolve-Path $env:ARBITER_V1_DIR).Path }

    $candidates = @(
        'D:\AI\task-arbiter',
        'C:\AI\task-arbiter',
        'E:\AI\task-arbiter',
        (Join-Path $env:USERPROFILE 'task-arbiter')
    )
    foreach ($c in $candidates) {
        if (Test-Path (Join-Path $c 'server.py')) { return $c }
    }
    # 退而求其次：只要有 data\state.json 也算
    foreach ($c in $candidates) {
        if (Test-Path (Join-Path $c 'data\state.json')) { return $c }
    }
    throw "找不到 v1 目录；请设置环境变量 ARBITER_V1_DIR（当前试过：$($candidates -join ', ')）"
}

function Get-V1StatePath   { return (Join-Path (Get-V1Dir) 'data\state.json') }
function Get-V1WrapDir     { return (Join-Path (Get-V1Dir) 'logs') }
function Get-V1WrapTask    { return (Join-Path (Get-V1Dir) 'wrap-task.ps1') }
function Get-V1StartScript { return (Join-Path (Get-V1Dir) 'start-arbiter.ps1') }
