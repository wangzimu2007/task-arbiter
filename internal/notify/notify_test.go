package notify

import (
	"testing"
	"time"
)

// at 造一个指定时分的时间（日期/时区不影响判定，只看时:分）。
func at(hour, minute int) time.Time {
	return time.Date(2026, 12, 2, hour, minute, 0, 0, time.Local)
}

func TestParseClock(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"00:00", 0, true},
		{"23:59", 23*60 + 59, true},
		{" 07:05 ", 7*60 + 5, true}, // 首尾空格容忍
		{"9:00", 0, false},          // 缺前导零
		{"24:00", 0, false},         // 免打扰不支持 24:00
		{"12:60", 0, false},         // 分钟越界
		{"12-00", 0, false},
		{"", 0, false},
		{"ab:cd", 0, false},
	}
	for _, c := range cases {
		got, ok := ParseClock(c.in)
		if ok != c.ok || (ok && got != c.want) {
			t.Fatalf("ParseClock(%q) = (%d,%v)，期望 (%d,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestFormatClock(t *testing.T) {
	cases := map[int]string{
		0:          "00:00",
		7*60 + 5:   "07:05",
		23*60 + 59: "23:59",
		-5:         "00:00", // 越界夹取，不 panic
		99999:      "23:59",
	}
	for in, want := range cases {
		if got := FormatClock(in); got != want {
			t.Fatalf("FormatClock(%d) = %q，期望 %q", in, got, want)
		}
	}
}

func TestValidateQuietRange(t *testing.T) {
	// 都空 = 不启用，合法
	if f, to, err := ValidateQuietRange("", ""); err != nil || f != "" || to != "" {
		t.Fatalf("都空应合法：%q %q %v", f, to, err)
	}
	if f, to, err := ValidateQuietRange("  ", "\t"); err != nil || f != "" || to != "" {
		t.Fatalf("纯空白应视为空：%q %q %v", f, to, err)
	}
	// 只填一端 = 非法
	if _, _, err := ValidateQuietRange("23:00", ""); err == nil {
		t.Fatal("只填开始时间应报错")
	}
	if _, _, err := ValidateQuietRange("", "07:00"); err == nil {
		t.Fatal("只填结束时间应报错")
	}
	// 常见跨零点合法，且会规范化前导零
	if f, to, err := ValidateQuietRange(" 9:00 ", "7:30"); err == nil {
		t.Fatalf("缺前导零应报错，实际 f=%q to=%q", f, to)
	}
	if f, to, err := ValidateQuietRange("23:00", "07:00"); err != nil || f != "23:00" || to != "07:00" {
		t.Fatalf("跨零点时段应合法：%q %q %v", f, to, err)
	}
	if _, _, err := ValidateQuietRange("25:00", "07:00"); err == nil {
		t.Fatal("25:00 应报错")
	}
}

func TestInQuietHours(t *testing.T) {
	cases := []struct {
		name string
		from string
		to   string
		now  time.Time
		want bool
	}{
		{"未配置（都空）", "", "", at(23, 30), false},
		{"非法格式（单端）", "23:00", "", at(23, 30), false},
		{"非法格式（乱填）", "x", "y", at(23, 30), false},
		{"起止相同视为未启用", "08:00", "08:00", at(8, 0), false},
		// 同日区间 [09:30, 12:00)
		{"同日：区间内", "09:30", "12:00", at(10, 0), true},
		{"同日：起点整点算静音", "09:30", "12:00", at(9, 30), true},
		{"同日：终点整点恢复", "09:30", "12:00", at(12, 0), false},
		{"同日：区间前", "09:30", "12:00", at(9, 29), false},
		// 跨零点区间 [23:00, 07:00)
		{"跨零点：23:30", "23:00", "07:00", at(23, 30), true},
		{"跨零点：00:00", "23:00", "07:00", at(0, 0), true},
		{"跨零点：06:59", "23:00", "07:00", at(6, 59), true},
		{"跨零点：07:00 恢复", "23:00", "07:00", at(7, 0), false},
		{"跨零点：12:00 不静音", "23:00", "07:00", at(12, 0), false},
		{"跨零点：22:59 不静音", "23:00", "07:00", at(22, 59), false},
		// 覆盖全天的极端写法（除相等外，start>end 只覆盖两端）
		{"00:01–23:59 两端外不静音", "00:01", "23:59", at(0, 0), false},
		{"00:01–23:59 区间内", "00:01", "23:59", at(12, 0), true},
	}
	for _, c := range cases {
		if got := InQuietHours(c.from, c.to, c.now); got != c.want {
			t.Fatalf("%s：InQuietHours(%q,%q,%s) = %v，期望 %v",
				c.name, c.from, c.to, c.now.Format("15:04"), got, c.want)
		}
	}
}

func TestValidateWechatURL(t *testing.T) {
	// 空 = 未配置，合法
	if err := ValidateWechatURL(""); err != nil {
		t.Fatalf("空 URL 应合法：%v", err)
	}
	if err := ValidateWechatURL("   "); err != nil {
		t.Fatalf("纯空白 URL 应合法：%v", err)
	}
	// 合法 https
	for _, u := range []string{
		"https://sctapi.ftqq.com/SCT123.send",
		"https://example.com/hook?token=abc",
	} {
		if err := ValidateWechatURL(u); err != nil {
			t.Fatalf("%q 应合法：%v", u, err)
		}
	}
	// 非法：http / 无主机 / 非 URL / 超长
	for _, u := range []string{
		"http://sctapi.ftqq.com/x.send",
		"https://",
		"ftp://example.com/x",
		"sctapi.ftqq.com/x",
		"https://" + string(make([]byte, 600)),
	} {
		if err := ValidateWechatURL(u); err == nil {
			t.Fatalf("%q 应被拒绝", u)
		}
	}
	// 长度边界：正好 500 合法（用一个合法长度的 URL 构造）
	long := "https://example.com/"
	for len(long) < MaxWechatURLLen {
		long += "a"
	}
	long = long[:MaxWechatURLLen]
	if err := ValidateWechatURL(long); err != nil {
		t.Fatalf("正好 %d 字符应合法：%v", MaxWechatURLLen, err)
	}
	if err := ValidateWechatURL(long + "a"); err == nil {
		t.Fatalf("%d 字符应被拒绝", MaxWechatURLLen+1)
	}
}
