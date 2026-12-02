package main

// T50 复审补充：CLI 口令来源优先级（避免 -passphrase 留在 argv/历史里）。

import "testing"

// TestResolveCLIPassphrasePrecedence：-passphrase > 环境变量；都没有则返回空（由调用方报错）。
func TestResolveCLIPassphrasePrecedence(t *testing.T) {
	// 1) 命令行参数优先级最高。
	t.Setenv("ARBITER_BACKUP_PASSPHRASE", "env-pass")
	got, err := resolveCLIPassphrase("flag-pass", false)
	if err != nil || got != "flag-pass" {
		t.Fatalf("应优先用 -passphrase：got=%q err=%v", got, err)
	}
	// 2) 没给参数时用环境变量（argv 不泄漏口令）。
	got, err = resolveCLIPassphrase("", false)
	if err != nil || got != "env-pass" {
		t.Fatalf("应回退到 ARBITER_BACKUP_PASSPHRASE：got=%q err=%v", got, err)
	}
	// 3) 两者都没有 → 空串、无错误（调用方决定是否要求口令）。
	t.Setenv("ARBITER_BACKUP_PASSPHRASE", "")
	got, err = resolveCLIPassphrase("", false)
	if err != nil || got != "" {
		t.Fatalf("无口令来源时应返回空：got=%q err=%v", got, err)
	}
	// 4) 空白参数不算口令（回退到环境变量）。
	t.Setenv("ARBITER_BACKUP_PASSPHRASE", "env-pass-2")
	got, err = resolveCLIPassphrase("   ", false)
	if err != nil || got != "env-pass-2" {
		t.Fatalf("空白 -passphrase 应回退到环境变量：got=%q err=%v", got, err)
	}
}
