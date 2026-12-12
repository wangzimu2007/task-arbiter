//go:build windows

// 桌面通知绑定（T35；T36 起微信改为服务端代发）。
//
// 分工：
//   - 规则（免打扰时段 / URL 校验）在 internal/notify，纯函数可测；
//   - 开关与配置存在 core.Settings（服务端 settings）；**T36 起 URL 读回已脱敏**，
//     桌面端只发 toast；微信推送改为 `App.WechatPush` 转发到服务端
//     `POST /api/notify/wechat`（服务端读库里的真实 URL 发送，见 internal/apibase）；
//   - 系统 toast 用 PowerShell 子进程发（WinRT ToastNotificationManager，失败退化
//     NotifyIcon 气泡）—— 不引入新依赖，Best-effort；
//   - 通知失败绝不阻塞主流程：发送失败只写 desktop.log，不把错误抛给调用方。
//
// 注入点（本文件顶部的 var）只给单测用：测试不真起 PowerShell。
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/notify"
)

const (
	// toastRunTimeout 是发一条系统 toast 的子进程超时（PowerShell 启动就有 1–3 秒开销）。
	toastRunTimeout = 60 * time.Second
	// toastTitleMax / toastBodyMax 是塞进 PowerShell 命令行的文本上限：
	// 应用内通知中心不受限，这里只保护「子进程命令行」不被超长文本撑爆。
	toastTitleMax = 120
	toastBodyMax  = 400
)

var (
	// toastRun 是发系统 toast 的注入点：默认起 PowerShell 子进程；测试替换成记录器。
	toastRun = runPowerShellToast
	// notifyNow 是「现在几点」的注入点：免打扰按本机墙上时间判断。
	notifyNow = time.Now
)

// psQuote 把任意文本包成 PowerShell 单引号字符串（单引号翻倍），杜绝命令注入。
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// clipRunes 截断到最多 n 个字符（按 rune，不切坏多字节字符）。
func clipRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// buildToastScript 构造发 Windows toast 的 PowerShell 脚本（纯函数，单测直接断言）。
//
// 优先 WinRT ToastNotificationManager（AUMID 用 Microsoft.Windows.PowerShell）；
// 非交互会话 / 系统通知被策略关闭时 WinRT 会抛异常，catch 后退化为
// System.Windows.Forms.NotifyIcon 气泡（观感旧一些，但不受 WinRT 注册限制）。
func buildToastScript(title, body string, sound bool, exePath string) string {
	title = clipRunes(strings.TrimSpace(title), toastTitleMax)
	body = clipRunes(strings.TrimSpace(body), toastBodyMax)
	if title == "" {
		title = "任务仲裁"
	}
	soundLine := "$sound = " + map[bool]string{true: "$true", false: "$false"}[sound]
	exeLine := "$exe = " + psQuote(exePath)
	return `$ErrorActionPreference = 'Stop'
$title = ` + psQuote(title) + `
$body = ` + psQuote(body) + `
` + soundLine + `
` + exeLine + `
function Open-Arbiter { try { Start-Process -FilePath $exe } catch {} }
try {
  [Windows.UI.Notifications.ToastNotificationManager, Windows.UI.Notifications, ContentType = WindowsRuntime] | Out-Null
  $template = [Windows.UI.Notifications.ToastNotificationManager]::GetTemplateContent([Windows.UI.Notifications.ToastTemplateType]::ToastText02)
  # 点击 toast 由 Windows 直接拉起当前 exe；不依赖这个 PowerShell 子进程是否还活着，
  # 所以通知中心里晚点再点也能进入主界面。进程内 single-instance 会唤醒已有窗口。
  $template.DocumentElement.SetAttribute('launch', $exe)
  $texts = $template.GetElementsByTagName('text')
  $texts.Item(0).AppendChild($template.CreateTextNode($title)) | Out-Null
  $texts.Item(1).AppendChild($template.CreateTextNode($body)) | Out-Null
  $audio = $template.CreateElement('audio')
  if ($sound) {
    $audio.SetAttribute('src', 'ms-winsoundevent:Notification.Default')
  } else {
    $audio.SetAttribute('silent', 'true')
  }
  $template.DocumentElement.AppendChild($audio) | Out-Null
  $toast = [Windows.UI.Notifications.ToastNotification]::new($template)
  $toast.add_Activated({ Open-Arbiter })
  [Windows.UI.Notifications.ToastNotificationManager]::CreateToastNotifier('Microsoft.Windows.PowerShell').Show($toast)
  # 保持进程 30 秒以接收点击；超时退出，不影响系统通知中心里的历史 toast。
  Start-Sleep -Seconds 30
} catch {
  Add-Type -AssemblyName System.Windows.Forms
  Add-Type -AssemblyName System.Drawing
  $n = New-Object System.Windows.Forms.NotifyIcon
  $n.Icon = [System.Drawing.SystemIcons]::Information
  $n.Visible = $true
  $n.add_BalloonTipClicked({ Open-Arbiter })
  $n.ShowBalloonTip(5000, $title, $body, [System.Windows.Forms.ToolTipIcon]::Info)
  Start-Sleep -Milliseconds 5200
  $n.Dispose()
}
`
}

// runPowerShellToast 起一个隐藏窗口的 PowerShell 跑 toast 脚本；失败返回错误（由调用方记日志）。
func runPowerShellToast(script string) error {
	ctx, cancel := context.WithTimeout(context.Background(), toastRunTimeout)
	cmd := exec.CommandContext(ctx, "powershell.exe", //nolint:gosec // 可执行文件是固定字面量 powershell.exe；脚本由 buildToastScript 生成，title/body/exePath 全部经 psQuote 单引号翻倍转义（TestBuildToastScriptQuotesAndClips），无裸拼接
		"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass",
		"-WindowStyle", "Hidden", "-Command", script)
	// 不创建控制台窗口：从 GUI 进程 fork 的 PowerShell 默认会闪一下黑框。
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Start(); err != nil {
		cancel()
		return err
	}
	// 不阻塞 Wails 调用：toast 进程要存活一段时间等点击。
	go func() {
		defer cancel()
		if err := cmd.Wait(); err != nil {
			logTray("系统 toast 子进程退出异常（已忽略）：" + err.Error())
		}
	}()
	return nil
}

// loadNotifySettings 读当前设置（/api/state 里那份 settings；服务模式与本地库模式同一套）。
//
// settings 在 StateSnapshot 返回值里是 core.Settings 结构体（真实现）或 map（测试替身），
// 统一走一次 JSON 往返解析，两种形状都能吃。
func (a *App) loadNotifySettings() (core.Settings, error) {
	if a == nil || a.srv == nil {
		return core.Settings{}, errors.New("数据源未就绪")
	}
	st, err := a.srv.StateSnapshot()
	if err != nil {
		return core.Settings{}, err
	}
	raw, ok := st["settings"]
	if !ok || raw == nil {
		return core.Settings{}, errors.New("状态里没有 settings")
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return core.Settings{}, fmt.Errorf("序列化设置失败：%w", err)
	}
	var s core.Settings
	if err := json.Unmarshal(b, &s); err != nil {
		return core.Settings{}, fmt.Errorf("解析设置失败：%w", err)
	}
	return s, nil
}

// Notify 发一条 Windows 系统 toast（best-effort）。
//
// 规则（与 internal/notify 的纯函数、前端镜像同一套）：
//   - NotifyToast=false → 返回中文错误说明「未开启」，不发送（设置里的测试按钮据此提示）；
//   - 免打扰时段 → 静默跳过，返回 nil（应用内通知中心仍然记录，见前端）；
//   - 子进程执行失败 → 只写 desktop.log，返回 nil —— 通知失败不影响任何主流程。
func (a *App) Notify(title, body string) error {
	st, err := a.loadNotifySettings()
	if err != nil {
		logTray("读取通知设置失败（跳过系统 toast）：" + err.Error())
		return nil
	}
	if !st.NotifyToast {
		return errors.New("系统通知未开启（设置 → 通知）")
	}
	if notify.InQuietHours(st.QuietFrom, st.QuietTo, notifyNow()) {
		logTray("免打扰时段，跳过系统 toast：" + clipRunes(strings.TrimSpace(title), 80))
		return nil
	}
	exePath, exeErr := os.Executable()
	if exeErr != nil {
		exePath = ""
	}
	if err := toastRun(buildToastScript(title, body, st.EffectiveNotifySound(), exePath)); err != nil {
		// 失败只写日志：系统通知是尽力而为，不能因为它打断用户正在做的事。
		logTray("系统 toast 发送失败（已忽略）：" + err.Error())
		return nil
	}
	return nil
}

// WechatPush 把一条通知推送到用户配置的微信 URL（Server酱 v3 等兼容服务）。
//
// T36 起改为**服务端代发**：settings.notifyWechatURL 已从所有 API 响应脱敏，
// 桌面端再也读不到真实 URL；这里只把 {title,desp} 转发给服务端
// `POST /api/notify/wechat`，由服务端读库里的 URL 发送（本机 + 桌面身份 +
// 每分钟 6 条限流）。URL 不经过桌面进程/日志，前端调用方式不变。
//
// 返回 JSON 状态串给前端展示（{"ok":true} 或
// {"ok":false,"skipped":true,"reason":"..."}）；发送失败（429/5xx）转成 error
// 给前端提示一次，不重试、不阻塞任何主流程。
func (a *App) WechatPush(title, body string) (string, error) {
	payload, err := json.Marshal(map[string]string{"title": title, "desp": body})
	if err != nil {
		return "", fmt.Errorf("微信推送失败：构造请求体失败：%w", err)
	}
	out, code := a.srv.HandleJSON("POST", "/api/notify/wechat", payload)
	raw := jsonString(out)
	if code == 200 {
		return raw, nil
	}
	detail := ""
	if s, ok := out["error"].(string); ok {
		detail = s
	}
	if detail == "" {
		detail = fmt.Sprintf("服务端返回 %d", code)
	}
	return "", errors.New(detail)
}
