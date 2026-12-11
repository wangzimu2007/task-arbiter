#Requires -Version 5.1
<#
.SYNOPSIS
    卸载 Ollama qwen3.8 27B，用于 task-arbiter 本地模型 stop。
.DESCRIPTION
    只执行 `ollama stop <model>`；不停止 Ollama 服务，不碰其他模型。
.NOTES
    退出码：0 成功/已卸载；2 找不到 ollama。
#>
[CmdletBinding()]
param()
$ErrorActionPreference = 'SilentlyContinue'
$model = 'qwen3.8:27b-abliterated'
$c = Get-Command ollama -ErrorAction SilentlyContinue
$ollama = if ($c) { $c.Source } elseif (Test-Path -LiteralPath (Join-Path $env:LOCALAPPDATA 'Programs\Ollama\ollama.exe')) { Join-Path $env:LOCALAPPDATA 'Programs\Ollama\ollama.exe' } else { $null }
if (-not $ollama) { Write-Error '找不到 ollama.exe'; exit 2 }
& $ollama stop $model *> $null
exit 0
