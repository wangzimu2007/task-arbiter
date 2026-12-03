<#
  gen-sbom.ps1 —— 生成 CycloneDX 1.5 JSON 软件物料清单（SBOM，T69）

  用途：
    发布产物需要一份可核查的依赖清单：Go modules 依赖（路径/版本/许可证）。
    只依赖 go 工具链与本机 module cache，**不联网、不依赖 syft**：
      - 依赖清单：`go mod edit -json`（离线解析 go.mod 的 Require/Replace，不做模块图解析）；
      - 许可证：读 <GOMODCACHE>\<模块>@<版本>\LICENSE* 文本做启发式识别，读不到标 unknown；
      - 为什么不用 `go list -m all`：它要为整张模块图拉 .info，离线/代理不通时直接失败。

  用法：
      .\scripts\gen-sbom.ps1                       # 输出 dist\sbom.json
      .\scripts\gen-sbom.ps1 -Out dist\sbom.json   # 同
      .\scripts\gen-sbom.ps1 -Out custom\sbom.json

  参数：
      -Out <path>      输出文件（相对仓库根；默认 dist\sbom.json）
      -RepoRoot <path> 仓库根（默认本脚本上一级）

  输出：CycloneDX 1.5 JSON（UTF-8 无 BOM），含 metadata.component、components、
        dependencies；许可证识别不到时 license.name = "unknown"。
  退出码：0 成功；1 生成失败；2 参数/环境错误（找不到 go/go.mod）。
  已知坑：
      - 模块未下载进 module cache 时许可证为 unknown（版本仍准确）；
      - 双许可模块只按文本命中记第一个（如 Apache+MIT 记 Apache-2.0），发布评审可人工复核；
      - 不包含 Go 标准库组件（metadata.properties 里记录 go 版本）。
#>
[CmdletBinding()]
param(
    [string]$Out = 'dist\sbom.json',
    [string]$RepoRoot = ''
)

$ErrorActionPreference = 'Stop'
. (Join-Path $PSScriptRoot 'release-lib.ps1')
Initialize-Utf8Console

$root = $RepoRoot
if (-not $root) { $root = Get-RepoRoot }
if (-not (Test-Path -LiteralPath $root)) {
    Write-Host ("FAIL 仓库根不存在：{0}" -f $root) -ForegroundColor Red
    exit 2
}
$root = (Resolve-Path -LiteralPath $root).Path

Push-Location $root
try {
    if (-not (Test-Path -LiteralPath (Join-Path $root 'go.mod'))) {
        Write-Host ("FAIL 找不到 go.mod：{0}" -f $root) -ForegroundColor Red
        exit 2
    }
    $go = Get-Command go -ErrorAction SilentlyContinue
    if (-not $go) {
        Write-Host 'FAIL 找不到 go 命令（SBOM 需要 go mod edit / go env）' -ForegroundColor Red
        exit 2
    }

    # 1) 离线读 go.mod（Require/Replace），不触发模块图解析。
    $modResult = Invoke-Native -FilePath $go.Source -Arguments @('mod', 'edit', '-json') -MergeStderr
    if ($modResult.Code -ne 0) {
        Write-Host ("FAIL go mod edit -json 失败：{0}" -f $modResult.Text) -ForegroundColor Red
        exit 1
    }
    $modJson = $modResult.Text | ConvertFrom-Json
    if (-not $modJson.Module -or -not $modJson.Module.Path) {
        Write-Host 'FAIL go.mod 解析结果缺少 module 路径' -ForegroundColor Red
        exit 1
    }

    $goVersion = 'unknown'
    $gr = Invoke-Native -FilePath $go.Source -Arguments @('version')
    if ($gr.Code -eq 0 -and $gr.Text.Trim()) { $goVersion = $gr.Text.Trim() }
    $modCache = ''
    $mr = Invoke-Native -FilePath $go.Source -Arguments @('env', 'GOMODCACHE')
    if ($mr.Code -eq 0) { $modCache = $mr.Text.Trim() }

    # 2) Replace 映射：go.mod 里 replace 后实际参与构建的是 New。
    $replaces = @{}
    if ($modJson.Replace) {
        foreach ($r in @($modJson.Replace)) {
            if ($r.Old -and $r.Old.Path) {
                $replaces[$r.Old.Path] = $r.New
            }
        }
    }

    $repoVersion = Get-RepoVersion
    $modulePath = [string]$modJson.Module.Path
    $appPurl = ('pkg:golang/{0}@{1}' -f $modulePath, $repoVersion)

    # 模块路径在 cache 里的转义：大写字母 → ! + 小写（Go module cache 规则）。
    function Get-EscapedModulePath([string]$Path) {
        $sb = New-Object System.Text.StringBuilder
        foreach ($ch in $Path.ToCharArray()) {
            if ([char]::IsUpper($ch)) {
                $null = $sb.Append('!').Append([char]::ToLowerInvariant($ch))
            } else {
                $null = $sb.Append($ch)
            }
        }
        return $sb.ToString()
    }

    function Get-ModuleLicense {
        param([string]$ModulePath, [string]$Version)
        $result = [pscustomobject]@{ Name = 'unknown'; Source = 'unknown'; Files = @() }
        $dir = ''
        if ($Version -and $modCache) {
            $cand = [IO.Path]::Combine($modCache, ((Get-EscapedModulePath $ModulePath) + '@' + $Version))
            if (Test-Path -LiteralPath $cand) { $dir = $cand }
        }
        if ((-not $dir) -and $ModulePath -and (Test-Path -LiteralPath $ModulePath -PathType Container)) {
            # replace 到本地目录：直接读该目录。
            $dir = (Resolve-Path -LiteralPath $ModulePath).Path
        }
        if (-not $dir) {
            $result.Source = 'module cache 未命中（可能未下载）'
            return $result
        }
        $files = @(Get-ChildItem -LiteralPath $dir -File -ErrorAction SilentlyContinue |
            Where-Object { $_.Name -match '^(LICEN[CS]E|COPYING|NOTICE|UNLICENSE)' } |
            Sort-Object Name)
        if ($files.Count -eq 0) {
            $result.Source = ('无 LICENSE 文件：{0}' -f $dir)
            return $result
        }
        $text = ''
        foreach ($f in $files) {
            try {
                $bytes = [IO.File]::ReadAllBytes($f.FullName)
                $take = [Math]::Min($bytes.Length, 20000)
                $text += [Text.Encoding]::UTF8.GetString($bytes, 0, $take) + "`n"
            } catch { }
        }
        $result.Files = @($files | ForEach-Object { $_.Name })
        $result.Source = ('module cache：{0}' -f (($result.Files) -join ', '))

        if ($text -match 'Apache License' -and $text -match 'Version 2\.0') { $result.Name = 'Apache-2.0'; return $result }
        if ($text -match 'GNU Affero General Public License') { $result.Name = 'AGPL-3.0'; return $result }
        if ($text -match 'GNU Lesser General Public License') {
            if ($text -match 'Version 3') { $result.Name = 'LGPL-3.0' } else { $result.Name = 'LGPL-2.1' }
            return $result
        }
        if ($text -match 'GNU GENERAL PUBLIC LICENSE') {
            if ($text -match 'Version 3') { $result.Name = 'GPL-3.0' } elseif ($text -match 'Version 2') { $result.Name = 'GPL-2.0' }
            return $result
        }
        if ($text -match 'Mozilla Public License' -and $text -match '2\.0') { $result.Name = 'MPL-2.0'; return $result }
        if ($text -match 'BSD Zero Clause') { $result.Name = '0BSD'; return $result }
        if ($text -match 'This is free and unencumbered software released into the public domain') { $result.Name = 'Unlicense'; return $result }
        if ($text -match 'Redistribution and use in source and binary forms') {
            if ($text -match 'Neither the name') { $result.Name = 'BSD-3-Clause' } else { $result.Name = 'BSD-2-Clause' }
            return $result
        }
        if ($text -match 'ISC License' -or $text -match 'Permission to use, copy, modify, and(/or)? distribute this software') {
            $result.Name = 'ISC'
            return $result
        }
        if ($text -match 'MIT License' -or $text -match 'Permission is hereby granted, free of charge, to any person obtaining a copy') {
            $result.Name = 'MIT'
            return $result
        }
        if ($text -match 'Creative Commons') {
            if ($text -match 'Attribution 4\.0') { $result.Name = 'CC-BY-4.0' } else { $result.Name = 'CC (see LICENSE)' }
            return $result
        }
        return $result
    }

    # 3) 组件：go.mod Require（含 indirect）+ Replace。
    $components = New-Object System.Collections.ArrayList
    $refs = New-Object System.Collections.ArrayList
    $unknown = 0
    $requireList = @()
    if ($modJson.Require) { $requireList = @($modJson.Require) }
    $requireList = @($requireList | Sort-Object { $_.Path })

    foreach ($req in $requireList) {
        $path = [string]$req.Path
        $ver = [string]$req.Version
        $replaced = $null
        if ($replaces.ContainsKey($path)) { $replaced = $replaces[$path] }
        if ($replaced) {
            $realPath = [string]$replaced.Path
            $realVer = [string]$replaced.Version
            if (-not $realVer) { $realVer = '(local)' }
            $license = Get-ModuleLicense -ModulePath $realPath -Version $realVer
        } else {
            $realPath = $path
            $realVer = $ver
            $license = Get-ModuleLicense -ModulePath $realPath -Version $realVer
        }
        if ($license.Name -eq 'unknown') { $unknown++ }
        if ($realVer -and $realVer -ne '(local)') {
            $purl = ('pkg:golang/{0}@{1}' -f $realPath, $realVer)
        } else {
            $purl = ('pkg:golang/{0}' -f $realPath)
        }
        $null = $refs.Add($purl)

        $props = New-Object System.Collections.ArrayList
        $null = $props.Add([ordered]@{ name = 'task-arbiter:licenseSource'; value = [string]$license.Source })
        $null = $props.Add([ordered]@{ name = 'task-arbiter:indirect'; value = ([bool]$req.Indirect).ToString().ToLowerInvariant() })
        if ($replaced) {
            $null = $props.Add([ordered]@{ name = 'task-arbiter:replace'; value = ('{0}@{1} -> {2}@{3}' -f $path, $ver, $realPath, $realVer) })
        }
        $comp = [ordered]@{
            type       = 'library'
            'bom-ref'  = $purl
            name       = $realPath
            version    = $realVer
            purl       = $purl
            scope      = 'required'
            licenses   = @(@{ license = @{ name = [string]$license.Name } })
            properties = @($props)
        }
        $null = $components.Add($comp)
    }

    # 4) serialNumber：按组件 purl 排序后哈希，保证同样依赖生成同样 serial（可复现）。
    $sortedRefs = @($refs | Sort-Object)
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
        $hashBytes = $sha.ComputeHash([Text.Encoding]::UTF8.GetBytes(($sortedRefs -join "`n")))
    } finally {
        $sha.Dispose()
    }
    $hex = ($hashBytes | ForEach-Object { $_.ToString('x2') }) -join ''
    $uuid = '{0}-{1}-{2}-{3}-{4}' -f $hex.Substring(0, 8), $hex.Substring(8, 4), $hex.Substring(12, 4), $hex.Substring(16, 4), $hex.Substring(20, 12)

    $now = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')
    $bom = [ordered]@{
        bomFormat    = 'CycloneDX'
        specVersion  = '1.5'
        serialNumber = ('urn:uuid:{0}' -f $uuid)
        version      = 1
        metadata     = [ordered]@{
            timestamp = $now
            tools     = @(@([ordered]@{ vendor = 'task-arbiter'; name = 'gen-sbom.ps1'; version = $repoVersion }))
            component = [ordered]@{
                type    = 'application'
                'bom-ref' = $appPurl
                name    = 'task-arbiter'
                version = $repoVersion
                purl    = $appPurl
            }
            properties = @(
                @([ordered]@{ name = 'task-arbiter:goVersion'; value = $goVersion }),
                @([ordered]@{ name = 'task-arbiter:modulePath'; value = $modulePath }),
                @([ordered]@{ name = 'task-arbiter:dependencyCount'; value = [string]$components.Count }),
                @([ordered]@{ name = 'task-arbiter:unknownLicenseCount'; value = [string]$unknown })
            )
        }
        components   = @($components)
        dependencies = @(
            [ordered]@{
                ref       = $appPurl
                dependsOn = @($sortedRefs)
            }
        )
    }

    $json = $bom | ConvertTo-Json -Depth 20
    $outPath = $Out
    if (-not [IO.Path]::IsPathRooted($outPath)) { $outPath = Join-Path $root $outPath }
    Write-TextFileUtf8 -Path $outPath -Content ($json + "`n")

    $sizeKB = [math]::Round((Get-Item -LiteralPath $outPath).Length / 1KB, 1)
    Write-Host ("SBOM：CycloneDX 1.5，组件 {0} 个（许可证 unknown {1} 个）" -f $components.Count, $unknown) -ForegroundColor Green
    Write-Host ("  输出：{0}（{1} KB）" -f $outPath, $sizeKB)
    Write-Host ("  Go：{0}" -f $goVersion)
    exit 0
} catch {
    Write-Host ("FAIL 生成 SBOM 失败：{0}" -f $_.Exception.Message) -ForegroundColor Red
    exit 1
} finally {
    Pop-Location
}
