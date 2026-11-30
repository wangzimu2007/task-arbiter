package adapters

import "testing"

func TestParseNvidiaSMI(t *testing.T) {
	cases := []struct {
		in          string
		total, used float64
		util        int
		ok          bool
	}{
		{"24564, 1024, 7\n", 23.98, 1.0, 7, true},
		{"  24564 , 1024 , 7  ", 23.98, 1.0, 7, true},
		{"24564, 1024, 7\n12288, 512, 50\n", 23.98, 1.0, 7, true}, // 多卡取第一行
		{"", 0, 0, 0, false},
		{"garbage", 0, 0, 0, false},
		{"24564, 1024", 0, 0, 0, false},
	}
	for _, c := range cases {
		total, used, util, err := ParseNvidiaSMI(c.in)
		if c.ok {
			if err != nil {
				t.Errorf("ParseNvidiaSMI(%q) 不该报错：%v", c.in, err)
				continue
			}
			if total < c.total-0.01 || total > c.total+0.01 {
				t.Errorf("total = %v want %v", total, c.total)
			}
			if used < c.used-0.01 || used > c.used+0.01 {
				t.Errorf("used = %v want %v", used, c.used)
			}
			if util != c.util {
				t.Errorf("util = %d want %d", util, c.util)
			}
		} else if err == nil {
			t.Errorf("ParseNvidiaSMI(%q) 应该报错", c.in)
		}
	}
}

func TestParseTasklistNames(t *testing.T) {
	out := "\"chrome.exe\",\"1234\",\"Console\",\"1\",\"100,000 K\"\n" +
		"\"MuMuPlayer.exe\",\"5678\",\"Console\",\"1\",\"200,000 K\"\n" +
		"\n" +
		"INFO: 没有匹配的任务\n"
	names := ParseTasklistNames(out)
	if len(names) != 2 || names[0] != "chrome.exe" || names[1] != "mumuplayer.exe" {
		t.Fatalf("解析结果不对：%v", names)
	}
	if got := ParseTasklistNames(""); len(got) != 0 {
		t.Fatalf("空输出应返回空：%v", got)
	}
}

func TestMatchForeground(t *testing.T) {
	names := []string{"chrome.exe", "yuanshen.exe", "starrail.exe", "mumuplayer.exe"}
	pats := []string{"yuanshen", "starrail"}
	hit := MatchForeground(names, pats)
	if len(hit) != 2 {
		t.Fatalf("应命中 2 个：%v", hit)
	}
	// 模拟器不在名单里，不该命中
	for _, h := range hit {
		if h == "mumuplayer.exe" {
			t.Fatalf("mumuplayer 不该命中")
		}
	}
	// 空名单
	if got := MatchForeground(names, nil); len(got) != 0 {
		t.Fatalf("空名单应无命中：%v", got)
	}
	// 大小写不敏感
	if got := MatchForeground([]string{"YuanShen.EXE"}, []string{"yuanshen"}); len(got) != 1 {
		t.Fatalf("应大小写不敏感：%v", got)
	}
}
