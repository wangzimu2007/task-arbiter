<#
  lan-firewall.ps1 —— 给「局域网访问」开一条 Windows 防火墙入站规则（只碰 Private 配置文件）

  谁调：
    用户手工（管理员 PowerShell）。arbiter/桌面端**不会**自动执行它 ——
    开防火墙端口属于系统安全设置，必须由人确认。

  用途：
    设置里打开 lanAccess 后，服务绑 0.0.0.0:<端口>，但 Windows 防火墙默认可能挡住
    别的设备（手机/其他电脑）。这个脚本只给该 TCP 端口放行「专用网络（Private）」；
    Domain（公司域）/ Public（咖啡厅、公共 Wi-Fi）一律不动。

  参数：
    -Action add|remove   默认 add
    -Port   8787         只放行/删除这一个 TCP 端口

  行为：
    add    ：先删同名旧规则再新建（端口从 8787 改到别的时，不会留下放行旧端口的规则）
             New-NetFirewallRule -DisplayName 'task-arbiter LAN API' -Direction Inbound
               -Protocol TCP -LocalPort <port> -Action Allow -Profile Private
    remove ：按 DisplayName 删除同名规则

  退出码：
    0 成功（remove 时"本来就没有"也算成功）
    1 非管理员 / 执行失败

  已知坑：
    - 必须管理员权限；普通权限会在开头就提示退出，不会改一半。
    - 只认 DisplayName。改名字后旧规则要手工清理（脚本不会按端口猜别的规则）。
#>
[CmdletBinding()]
param(
    [ValidateSet('add', 'remove')]
    [string]$Action = 'add',

    [ValidateRange(1, 65535)]
    [int]$Port = 8787
)

$ErrorActionPreference = 'Stop'
$ruleName = 'task-arbiter LAN API'

# 管理员检查：NetSecurity 的写 cmdlet 在非提权时会报"拒绝访问"，
# 提前说清楚比让用户看一坨英文错误好排查。
$identity = [Security.Principal.WindowsIdentity]::GetCurrent()
$principal = New-Object Security.Principal.WindowsPrincipal($identity)
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Host '需要管理员权限：请以管理员身份打开 PowerShell，再运行本脚本。' -ForegroundColor Red
    exit 1
}

try {
    switch ($Action) {
        'add' {
            $old = Get-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue
            if ($old) {
                $old | Remove-NetFirewallRule -ErrorAction Stop
                Write-Host "已删除旧规则：$ruleName"
            }
            New-NetFirewallRule -DisplayName $ruleName -Direction Inbound -Protocol TCP `
                -LocalPort $Port -Action Allow -Profile Private `
                -Description 'Task Arbiter 局域网 API（仅专用网络）' | Out-Null
            Write-Host "已放行入站 TCP $Port（仅 Private 网络）" -ForegroundColor Green
            Write-Host "验证：Get-NetFirewallRule -DisplayName '$ruleName' | Format-List"
        }
        'remove' {
            $rules = Get-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue
            if (-not $rules) {
                Write-Host "没有找到规则 $ruleName（无需删除）"
                exit 0
            }
            $rules | Remove-NetFirewallRule -ErrorAction Stop
            Write-Host "已删除规则：$ruleName" -ForegroundColor Green
        }
    }
    exit 0
}
catch {
    Write-Host ("执行失败：" + $_.Exception.Message) -ForegroundColor Red
    exit 1
}
