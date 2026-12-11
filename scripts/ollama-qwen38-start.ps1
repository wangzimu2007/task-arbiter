#Requires -Version 5.1
<#
.SYNOPSIS
    托管启动 Ollama qwen3.8 27B（32K 上下文），用于 task-arbiter 本地模型 start。
.DESCRIPTION
    1) 找 ollama.exe；2) 服务未起则启动 `ollama serve`；3) 用 /api/generate 预加载模型；
    4) 设 num_ctx=32768、keep_alive=-1；退出 0 表示 loaded。
    不杀其他 Ollama 模型；不修改 Modelfile。
.NOTES
    退出码：0 成功；2 找不到 ollama；3 服务未就绪；4 预加载失败。
#>
[CmdletBinding()]
param()

$ErrorActionPreference = 'Stop'
$model = 'qwen3.8:27b-abliterated'
$ctx = 32768

function Find-Ollama {
    $c = Get-Command ollama -ErrorAction SilentlyContinue
    if ($c) { return $c.Source }
    foreach ($p in @(
            (Join-Path $env:LOCALAPPDATA 'Programs\Ollama\ollama.exe'),
            (Join-Path $env:ProgramFiles 'Ollama\ollama.exe')
        )) {
        if (Test-Path -LiteralPath $p) { return $p }
    }
    $users = Join-Path $env:SystemDrive 'Users'
    if (Test-Path -LiteralPath $users) {
        foreach ($d in Get-ChildItem -LiteralPath $users -Directory -ErrorAction SilentlyContinue) {
            $p = Join-Path $d.FullName 'AppData\Local\Programs\Ollama\ollama.exe'
            if (Test-Path -LiteralPath $p) { return $p }
        }
    }
    return $null
}

$ollama = Find-Ollama
if (-not $ollama) { Write-Error '找不到 ollama.exe'; exit 2 }

function Test-Ollama {
    try { Invoke-RestMethod 'http://127.0.0.1:11434/api/tags' -TimeoutSec 2 | Out-Null; return $true } catch { return $false }
}

if (-not (Test-Ollama)) {
    Start-Process -FilePath $ollama -ArgumentList 'serve' -WindowStyle Hidden | Out-Null
    $ok = $false
    for ($i = 0; $i -lt 30; $i++) {
        Start-Sleep -Seconds 1
        if (Test-Ollama) { $ok = $true; break }
    }
    if (-not $ok) { Write-Error 'ollama serve 未就绪'; exit 3 }
}

$body = @{
    model = $model
    prompt = 'hi'
    stream = $false
    keep_alive = -1
    options = @{ num_ctx = $ctx; num_predict = 4 }
} | ConvertTo-Json -Depth 4 -Compress
try {
    Invoke-RestMethod 'http://127.0.0.1:11434/api/generate' -Method Post -ContentType 'application/json' -Body $body -TimeoutSec 240 | Out-Null
} catch {
    Write-Error ('预加载失败：' + $_.Exception.Message)
    exit 4
}
exit 0
