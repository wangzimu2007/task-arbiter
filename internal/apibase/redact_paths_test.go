package apibase

// 复审安全项：本机绝对路径脱敏。备份错误文本里可能带 DB/备份目录路径，
// 而 state / 通知 / 审计都可能被 LAN 只读档读到 —— 这三处出口必须统一清洗。

import (
	"strings"
	"testing"
)

func TestRedactLocalPaths(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "盘符路径 + 冒号错误原因",
			in:   `open C:\Users\a b\AppData\Local\Temp\t58\data\backups: Access is denied.`,
			want: `open <path>: Access is denied.`,
		},
		{
			name: "中文错误前缀",
			in:   `创建备份目录失败：mkdir E:\task-arbiter-v2\data\backups: The system cannot find the path specified.`,
			want: `创建备份目录失败：mkdir <path>: The system cannot find the path specified.`,
		},
		{
			name: "UNC 路径",
			in:   `\\server\share\dir\arbiter.db: 拒绝访问`,
			want: `<path>: 拒绝访问`,
		},
		{
			name: "只有根路径",
			in:   `E:\ 不可写`,
			want: `<path> 不可写`,
		},
		{
			name: "无路径原样返回",
			in:   `database is locked`,
			want: `database is locked`,
		},
		{
			name: "多个路径全部替换",
			in:   `copy C:\a\b.db to D:\c\d.db failed`,
			want: `copy <path> to <path> failed`,
		},
		{
			name: "空串",
			in:   ``,
			want: ``,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := redactLocalPaths(tc.in); got != tc.want {
				t.Fatalf("redactLocalPaths 结果不对\n in: %q\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestRedactLocalPathsKeepsRelativeRefs 钉住「只打绝对路径」：相对路径/文件名不动，
// 避免把用户真正需要的备份文件名也替换掉。
func TestRedactLocalPathsKeepsRelativeRefs(t *testing.T) {
	in := `backups\arbiter-20261202-010203.db 与 arbiter.db 都正常`
	if got := redactLocalPaths(in); got != in {
		t.Fatalf("相对路径不应被脱敏：%q", got)
	}
	if strings.Contains(redactLocalPaths(`C:\x\y.db`), `C:\`) {
		t.Fatalf("绝对路径应被替换")
	}
}
