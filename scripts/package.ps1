<#
  package.ps1 —— 把桌面版打成可分发的 zip（可选 NSIS 安装包）

  产物：dist\arbiter-<版本>-<commit>-win64.zip
        dist\arbiter-<版本>-<commit>-win64.zip.sha256（SHA256 校验文件）
  版本：单一来源 internal/buildinfo —— HEAD 上有语义化 tag 用 tag，否则用 DevVersion
        （当前 0.0.1-dev）；构建时用 -ldflags 注入 version/commit/buildTime 并**构建前自验**。
  用法：
      .\scripts\package.ps1                    # 只打 zip
      .\scripts\package.ps1 -Nsis -AllowNsis    # 首版默认排除 NSIS；确需生成安装器需显式 -AllowNsis（另行走隔离 VM 验收）
      .\scripts\package.ps1 -SkipHardcodeCheck # 跳过「写死路径」门禁（不建议）
  门禁：打包前自动跑 scripts\check-hardcodes.ps1，有未白名单的写死路径就中止。
  退出码：0 成功；1 失败（含写死路径检查不通过、ldflags 注入自验失败）
#>
param(
    [switch]$Nsis,
    [switch]$AllowNsis,
    [switch]$SkipHardcodeCheck
)

$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $PSScriptRoot
Push-Location $root

. (Join-Path $PSScriptRoot 'release-lib.ps1')

function Fail($m) { Write-Host "FAIL $m" -ForegroundColor Red; Pop-Location; exit 1 }

# R2-01 / R3-V1 A1：首版发行排除 NSIS 卸载路径（递归清理风险，见 docs/RELEASE.md）。
# -Nsis 仍保留给未来/另行验收，但必须显式 -AllowNsis；默认只打便携 zip。
if ($Nsis -and -not $AllowNsis) {
    Fail '首版发行排除 NSIS 安装器（R2-01 / R3-V1 A1）：默认只打便携 zip；如确需生成安装器，请显式加 -AllowNsis 并另行完成隔离 VM 安装/卸载验收'
}

# 0) 防回归：代码/脚本里不许写死本机绝对路径（AGENTS §3）。
#    阻断式门禁：宁可打不了包，也别把带个人路径的产物发出去；-SkipHardcodeCheck 可临时跳过。
if (-not $SkipHardcodeCheck) {
    Write-Host '检查写死路径…' -ForegroundColor Cyan
    & (Join-Path $PSScriptRoot 'check-hardcodes.ps1')
    if ($LASTEXITCODE -ne 0) {
        Fail '写死路径检查未通过（见上）；修掉或加 HARDCODE-OK / 进 scripts\hardcodes-allowlist.txt 后重跑，或用 -SkipHardcodeCheck 跳过'
    }
}

# 0.5) 上线硬前提提醒（非阻断：打包 ≠ 部署）。
#     部署/启用服务前必须：管理员执行 harden-data-acl.ps1 -IncludeRepoRoot，且
#     check-data-acl.ps1 exit 0。未收紧 ACL 时脚本/可执行文件可被本机用户改写，
#     提权任务（ArbiterDeploy）执行它们 = 提权执行任意代码。这里只醒目告警、不阻断打包。
$aclCheck = Join-Path $PSScriptRoot 'check-data-acl.ps1'
if (Test-Path -LiteralPath $aclCheck) {
    Write-Host '检查运行目录 ACL（上线硬前提；打包不阻断）…' -ForegroundColor Cyan
    & $aclCheck 2>&1 | Select-Object -Last 8 | ForEach-Object { Write-Host $_ }
    if ($LASTEXITCODE -ne 0) {
        Write-Host ''
        Write-Host '!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!' -ForegroundColor Red
        Write-Host '!! 未收紧 ACL，禁止上线！                                          !!' -ForegroundColor Red
        Write-Host '!! 先以管理员运行：scripts\harden-data-acl.ps1 -IncludeRepoRoot   !!' -ForegroundColor Red
        Write-Host '!! 并确认：scripts\check-data-acl.ps1 返回 0，再部署/启用服务。   !!' -ForegroundColor Red
        Write-Host '!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!' -ForegroundColor Red
    }
}

# 版本号：单一来源 internal/buildinfo（HEAD tag > DevVersion）+ git 短 sha。
# 构建时用 -ldflags 注入 buildinfo.Version/Commit/BuildTime，并且**先构建一个 CLI 自验**
# 注入是否真的可读（T71 遗留问题：以前版本号只来自旧 bin\arbiter.exe，wails 构建不注入）。
$version = Get-RepoVersion
$sha = Get-GitShortSha
if ($sha -eq 'unknown') { $sha = 'nogit' }
$buildTime = Get-BuildTimeUtc
$ldflags = Get-GoLdflags -Version $version -Commit $sha -BuildTime $buildTime
# 文件名里 '+' 会带来 shell/URL 歧义（SemVer 构建元数据），统一换成 '-'；展示版本不变。
$fileVersion = $version -replace '\+', '-'
$name = "arbiter-$fileVersion-$sha-win64"
Write-Host "打包 $name" -ForegroundColor Cyan
Write-Host ("版本注入：{0} (commit {1}, built {2})" -f $version, $sha, $buildTime) -ForegroundColor DarkGray

# 1) 版本注入自验：用同一串 -ldflags 构建 CLI，运行 version -json 断言可读。
$goExe = (Get-Command go -ErrorAction SilentlyContinue)
if (-not $goExe) { Fail '找不到 go 命令' }
$checkExe = Join-Path $env:TEMP ('arbiter-versioncheck-' + [guid]::NewGuid().ToString('N') + '.exe')
try {
    Write-Host '自验 -ldflags 版本注入…' -ForegroundColor Cyan
    $build = Invoke-Native -FilePath $goExe.Source -Arguments @('build', '-ldflags', $ldflags, '-o', $checkExe, './cmd/arbiter') -MergeStderr
    if ($build.Code -ne 0) { Fail ("版本注入自验：go build 失败`n" + $build.Text) }
    $vr = Invoke-Native -FilePath $checkExe -Arguments @('version', '-json')
    if ($vr.Code -ne 0) { Fail ("版本注入自验：arbiter version -json 失败`n" + $vr.Text) }
    $info = ($vr.Text | ConvertFrom-Json)
    if ([string]$info.version -ne $version) { Fail ("版本注入自验失败：期望 version={0}，实际 {1}" -f $version, $info.version) }
    if ([string]$info.commit -ne $sha) { Fail ("版本注入自验失败：期望 commit={0}，实际 {1}" -f $sha, $info.commit) }
    Write-Host ("  OK version={0} commit={1}" -f $info.version, $info.commit) -ForegroundColor Green
} finally {
    if (Test-Path -LiteralPath $checkExe) { Remove-Item -LiteralPath $checkExe -Force -ErrorAction SilentlyContinue }
}

# 2) 构建桌面 exe（-ldflags 同时注入桌面端的 core.Version）
$wails = Get-Command wails -ErrorAction SilentlyContinue
if (-not $wails) { Fail '找不到 wails 命令（安装见 docs/DESKTOP.md）' }
Push-Location 'cmd\desktop'
try {
    $wb = Invoke-Native -FilePath $wails.Source -Arguments @('build', '-s', '-ldflags', $ldflags) -MergeStderr
} finally {
    Pop-Location
}
$wb.Lines | Select-Object -Last 2 | ForEach-Object { Write-Host $_ }
if ($wb.Code -ne 0) { Fail ("wails build 失败（exit {0}）`n{1}" -f $wb.Code, $wb.Text) }
$exe = 'cmd\desktop\build\bin\arbiter.exe'
if (-not (Test-Path $exe)) { Fail "找不到 $exe" }

# 3) 组装
$stage = Join-Path 'dist' $name
if (Test-Path $stage) { Remove-Item $stage -Recurse -Force }
  New-Item -ItemType Directory -Force -Path $stage | Out-Null
  Copy-Item $exe (Join-Path $stage 'arbiter.exe') -Force
  $stageScripts = Join-Path $stage 'scripts'
  New-Item -ItemType Directory -Force -Path $stageScripts | Out-Null
  Copy-Item (Join-Path $root 'scripts\gpu-process-memory.ps1') (Join-Path $stageScripts 'gpu-process-memory.ps1') -Force

$lines = @(
    "task-arbiter $version ($sha, built $buildTime) —— 任务仲裁桌面版（Windows x64）",
    "",
    "## 这是什么",
    "本地任务调度器：按上课/保留时段与资源（GPU/显存/CPU/内存/前台）发放租约，",
    "让自动化任务排队跑，不互相抢资源。数据全在本机。",
    "",
    "## 第一次运行（首版：服务 + 桌面客户端；R3-V3 C17）",
    "首版不提供「双击桌面自动建库」的便携模式：未发现本机服务且本地库不存在时，桌面端会退出，",
    "避免静默建空库或绕开单写者。请按下述任一方式初始化：",
    "1. 推荐：先安装/启动本机服务（管理员执行仓库 scripts\\deploy.ps1，步骤见 docs\\DEPLOY-RUNBOOK.md）；",
    "   服务负责建库、默认容量与迁移；",
    "2. 确认服务健康：http://127.0.0.1:8787/api/health；",
    "3. 再启动桌面端（本 zip 内 arbiter.exe；安装版由部署脚本放到 Program Files）；",
    "4. 便携本地模式（可选）：.\\arbiter.exe -allow-local-write —— 首次会在本地建库并写入默认容量",
    "   （cpu=2,gpu=0,foreground=1,network=1）；本地可写模式需带该开关，同一时间只允许一个写者；",
    "5. 从 v1 迁移数据（可选）：在仓库目录跑",
    "   .\\scripts\\migrate.ps1 -From <v1 数据目录>\\data\\state.json -Apply",
    "",
    "## 端口与并行运行",
    "- 桌面端优先连接本机服务（HTTP）；未发现服务时回退本地库（默认只读；-allow-local-write 才可写）",
    "- 命令行服务（arbiter.exe serve）默认监听 127.0.0.1:8787（自动端口以 service-addr 为准）",
    "- 不要有两个进程同时写同一个 .db；同时跑时用不同的 -db 或环境变量 ARBITER_DB",
    "",
    "## 界面",
    "- 顶部胶囊：绿=可用（自动化可以跑）/ 红=保留（需要批准）",
    "- 卡片：VRAM 真可用 / 内存 / CPU / 当前周与时段",
    "- 表格：租约（可释放）、待批准（可批准/删除）、今日可用时段",
    "- 关闭窗口 = 收到托盘，不退出；托盘菜单「退出」才真退出",
    "",
    "## 数据与卸载",
    "- 数据库：data\arbiter.db（删掉就是重置）",
    "- 日志：logs\desktop.log",
    "- 卸载：直接删除整个目录，无注册表残留",
    "",
    "## 版本与校验",
    "- 版本：$version（commit $sha，构建时间 $buildTime）",
    "- 完整性：用同目录 <zip>.sha256 与发布物对哈希（sha256sum 格式）",
    "- SBOM：发布仓库 dist\sbom.json（CycloneDX 1.5，scripts\gen-sbom.ps1 生成）",
    "",
    "## 已知限制",
      "- 只有 Windows x64",
      "- 便携包已随包携带 scripts\gpu-process-memory.ps1（GPU 进程显存观测用；程序优先从自身目录旁 scripts\ 定位）",
      "- 托盘图标可能被 Windows 收进溢出区",
    "- 安装包（NSIS）需要额外安装 NSIS 才能生成；当前只提供便携 zip"
)
[IO.File]::WriteAllLines((Join-Path $stage 'README.txt'), $lines, (New-Object System.Text.UTF8Encoding($false)))
Copy-Item (Join-Path $stage 'README.txt') 'dist\README.txt' -Force

$zip = Join-Path 'dist' ($name + '.zip')
if (Test-Path $zip) { Remove-Item $zip -Force }
Compress-Archive -Path (Join-Path $stage '*') -DestinationPath $zip -CompressionLevel Optimal
$mb = [math]::Round((Get-Item $zip).Length / 1MB, 1)
Write-Host ("zip 产物：{0}（{1} MB）" -f $zip, $mb) -ForegroundColor Green

# 3.5) 产物哈希：<zip>.sha256（sha256sum 格式），供发布清单/分发渠道校验。
$hash = Get-ArtifactSha256 -Path $zip
$sidecar = $zip + '.sha256'
Write-TextFileUtf8 -Path $sidecar -Content ("{0}  {1}" -f $hash, (Split-Path -Leaf $zip))
Write-Host ("SHA256：{0}" -f $hash) -ForegroundColor Green
Write-Host ("校验文件：{0}" -f $sidecar) -ForegroundColor Green

# 4) 可选：NSIS 安装包
if ($Nsis) {
    $makensis = Get-Command makensis -ErrorAction SilentlyContinue
    if (-not $makensis) {
        # install 之后系统 PATH 变了，但当前进程继承的是旧环境；
        # 所以先查注册表拿 NSIS 安装位置（可能不在系统盘），再回退常见目录；
        # 找到就临时加进 PATH（不改系统设置）。
        $nsisDirs = @()
        foreach ($key in @(
            'HKLM:\SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\Uninstall\NSIS',
            'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Uninstall\NSIS'
        )) {
            try {
                $loc = (Get-ItemProperty -Path $key -Name InstallLocation -ErrorAction Stop).InstallLocation
                if ($loc) { $nsisDirs += $loc.TrimEnd('\') }
            } catch { }
        }
        # 注册表没有时回退常见安装目录
        $nsisDirs += @('C:\Program Files (x86)\NSIS', 'C:\Program Files\NSIS')  # HARDCODE-OK: NSIS 默认安装目录，仅作回退
        foreach ($cand in $nsisDirs) {
            $exe = Join-Path $cand 'makensis.exe'
            if (Test-Path $exe) {
                $env:Path = "$cand;$env:Path"
                $makensis = Get-Command makensis -ErrorAction SilentlyContinue
                Write-Host "  （从安装目录找到 NSIS：$exe）" -ForegroundColor DarkGray
                break
            }
        }
    }
    if (-not $makensis) {
        Write-Host '跳过 NSIS：没找到 makensis（NSIS 未安装）。' -ForegroundColor Yellow
        Write-Host '  wails 缺 makensis 时只打 warning 且退出码 0，容易误判成功。' -ForegroundColor DarkGray
        Write-Host '  需要安装包时：winget install NSIS.NSIS 后重跑 .\scripts\package.ps1 -Nsis' -ForegroundColor DarkGray
        Write-Host '  （脚本会先查注册表再回退默认安装目录，不要求 makensis 在 PATH 里）' -ForegroundColor DarkGray
    } else {
        Write-Host '尝试 NSIS 安装包…' -ForegroundColor Cyan
        Push-Location 'cmd\desktop'
        try {
            $nb = Invoke-Native -FilePath $wails.Source -Arguments @('build', '-s', '-nsis', '-ldflags', $ldflags) -MergeStderr
        } finally {
            Pop-Location
        }
        $out = $nb.Lines
        $nsisCode = $nb.Code
        if ($nsisCode -eq 0) {
            $inno = Get-ChildItem 'cmd\desktop\build\bin' -Filter '*installer*.exe' -ErrorAction SilentlyContinue
            if ($inno) { Write-Host ("NSIS 产物：" + ($inno.Name -join ', ')) -ForegroundColor Green }
            else { Write-Host 'NSIS 退出码 0 但没有 installer 产物，请看上面的日志' -ForegroundColor Yellow }
        } else {
            Write-Host 'NSIS 失败（不中断打包）。原因：' -ForegroundColor Yellow
            $out | Select-Object -Last 6 | ForEach-Object { Write-Host "  $_" }
        }
    }
}

Pop-Location
exit 0
