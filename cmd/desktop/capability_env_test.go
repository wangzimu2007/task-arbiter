//go:build windows

package main

// T53：桌面壳侧的 capability 环境变量注入。
//
// 服务端与桌面壳读同一个 ARBITER_DESKTOP_CAP：环境变量优先于 desktop-cap.txt，
// 演练/无人值守时两边给同一个值即可，不需要把 capability 落盘。

import (
	"strings"
	"testing"

	"github.com/wangzimu2007/task-arbiter/internal/apibase"
)

// TestDesktopCapFromEnv：合法 64 hex 环境变量被采用；缓存/Reload 都保持环境变量值，
// 且不尝试读文件（CapabilityPath 为空）。
func TestDesktopCapFromEnv(t *testing.T) {
	cap := strings.Repeat("ab", 32)
	t.Setenv(apibase.EnvDesktopCap, cap)

	if got, ok := desktopCapFromEnv(); !ok || got != cap {
		t.Fatalf("desktopCapFromEnv = %q,%v want %q,true", got, ok, cap)
	}

	var d desktopCapability
	if got := d.Get(); got != cap {
		t.Fatalf("Get = %q want 环境变量值 %q", got, cap)
	}
	if err := d.Err(); err != nil {
		t.Fatalf("读环境变量不该报错：%v", err)
	}
	if p := d.CapabilityPath(); p != "" {
		t.Fatalf("环境变量来源不该有文件路径：%q", p)
	}
	if got := d.Reload(); got != cap {
		t.Fatalf("Reload = %q want %q", got, cap)
	}
}

// TestDesktopCapEnvInvalidIgnored：非 64 hex 忽略，落回文件路径（不会把非法值发给服务端）。
func TestDesktopCapEnvInvalidIgnored(t *testing.T) {
	for _, bad := range []string{"", "xyz", strings.Repeat("z", 64), strings.Repeat("ab", 31)} {
		t.Setenv(apibase.EnvDesktopCap, bad)
		if got, ok := desktopCapFromEnv(); ok {
			t.Fatalf("非法环境变量 %q 不该被采用：%q", bad, got)
		}
	}
}
