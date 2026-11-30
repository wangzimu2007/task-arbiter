<#
  package.ps1 —— 把桌面版打成可分发的 zip（可选 NSIS 安装包）

  产物：
      dist\arbiter-<版本>-<commit>-win64.zip
      dist\README.txt（包内说明，同时留在仓库 dist 目录便于查看）

  用法：
      .\scripts\package.ps1              # 只打 zip
      .\scripts\package.ps1 -Nsis        # 再尝试 NSIS 安装包（失败只记录，不中断）

  退出码：0 成功；1 失败
#>
param(
    [switch]$Nsis
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root

function Fail($m) { Write-Host "FAIL $m" -ForegroundColor Red; Pop-Location; exit 1 }

# 版本号：core.Version + git 短 sha
$version = (& 'E:\task-arbiter-v2\bin\arbiter.exe' version 2>$null) -replace '^task-arbiter\s+', ''
if (-not $version) { $version = '0.0.1-dev' }
$sha = (& git rev-parse --short HEAD) 2>$null
if (-not $sha) { $sha = 'nogit' }
$name = "arbiter-$version-$sha-win64"
Write-Host "打包 $name" -ForegroundColor Cyan

# 1) 构建桌面 exe
Push-Location 'cmd\desktop'
& wails build -s 2>&1 | Select-Object -Last 2
$code = $LASTEXITCODE
Pop-Location
if ($code -ne 0) { Fail 'wails build 失败' }
$exe = 'cmd\desktop\build\bin\arbiter.exe'
if (-not (Test-Path $exe)) { Fail "找不到 $exe" }

# 2) 组装
$stage = Join-Path 'dist' $name
if (Test-Path $stage) { Remove-Item $stage -Recurse -Force }
New-Item -ItemType Directory -Force -Path $stage | Out-Null
Copy-Item $exe (Join-Path $stage 'arbiter.exe') -Force

$readme = @"
task-arbiter $version ($sha) —— 任务仲裁桌面版（Windows x64）

## 这是什么
本地任务调度器：按上课/保留时段与资源（GPU/显存/CPU/内存/前台）发放租约，
让自动化任务排队跑，不互相抢资源。数据全在本机。

## 第一次运行
1. 双击 arbiter.exe
2. 默认读取 exe 同级 data\arbiter.db；没有就自动新建空库
3. 从 v1 迁移数据（可选）：
   arbiter.exe 没有命令行导入，请用仓库里的 scripts\migrate.ps1：
       .\scripts\migrate.ps1 -From D:\AI\task-arbiter\data\state.json -Apply
   （会把 v1 的 state.json 导入 dist\..\data\arbiter.db）

## 端口与并行运行
- 桌面版**不监听端口**，直接读写 SQLite
- 如果你还要同时跑命令行服务（arbiter.exe serve），默认监听 127.0.0.1:8788
- **不要有两个进程同时写同一个 .db 文件**；同时跑时用不同的 -db 路径
  或用环境变量 ARBITER_DB 指到不同文件

## 界面
- 顶部胶囊：绿=可用（自动化可以跑）/ 红=保留（需要批准）
- 卡片：VRAM 真可用 / 内存 / CPU / 当前周与时段
- 表格：租约（可释放）、待批准（可批准）、今日可用时段
- 关闭窗口 = 收到托盘，不退出；托盘菜单里「退出」才真退出

## 数据与卸载
- 数据库：data\arbiter.db（删掉就是重置）
- 日志：logs\desktop.log
- 卸载：直接删除整个目录，无注册表残留

## 已知限制
- 只有 Windows x64
- 托盘图标颜色随时段变化，但 Windows 可能把它收进溢出区
- 写操作目前只支持：批准任务 / 释放租约（删除任务在 API 里有，界面未暴露）
"@
[IO.File]::WriteAllText((Join-Path $stage 'README.txt'), $readme, (New-Object System.Text.UTF8Encoding($false)))
Copy-Item (Join-Path $stage 'README.txt') 'dist\README.txt' -Force

$zip = Join-Path 'dist' ($name + '.zip')
if (Test-Path $zip) { Remove-Item $zip -Force }
Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $zip -CompressionLevel Optimal
$mb = [math]::Round((Get-Item $zip).Length / 1MB, 1)
Write-Host ("zip 产物：{0}（{1} MB）" -f $zip, $mb) -ForegroundColor Green

# 3) 可选：NSIS 安装包
if ($Nsis) {
    $makensis = Get-Command makensis -ErrorAction SilentlyContinue
    if (-not $makensis) {
        Write-Host '跳过 NSIS：没找到 makensis（NSIS 未安装）。' -ForegroundColor Yellow
        Write-Host '  说明：wails 在缺 makensis 时只打 warning 且退出码 0，很容易误以为成功。' -ForegroundColor DarkGray
        Write-Host '  需要安装包时：装 NSIS 后重跑 .\scripts\package.ps1 -Nsis' -ForegroundColor DarkGray
    } else {
        Write-Host '尝试 NSIS 安装包…' -ForegroundColor Cyan
        Push-Location 'cmd\desktop'
        $out = & wails build -s -nsis 2>&1
        $nsisCode = $LASTEXITCODE
        Pop-Location
        if ($nsisCode -eq 0) {
            $inno = Get-ChildItem 'cmd\desktop\build\bin' -Filter '*installer*.exe' -ErrorAction SilentlyContinue
            if ($inno) {
                Write-Host ("NSIS 产物：" + ($inno.Name -join ', ')) -ForegroundColor Green
            } else {
                Write-Host 'NSIS 退出码 0 但没有 installer 产物，请看上面的日志' -ForegroundColor Yellow
            }
        } else {
            Write-Host 'NSIS 失败（不中断打包）。原因：' -ForegroundColor Yellow
            $out | Select-Object -Last 6 | ForEach-Object { Write-Host "  $_" }
        }
    }
}

Pop-Location
exit 0
