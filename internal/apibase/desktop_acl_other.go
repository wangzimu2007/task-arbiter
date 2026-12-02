//go:build !windows

package apibase

// T22 加固第五轮：非 Windows 平台没有 ACL 检查（生产目标只有 Windows）。
//
// 返回 false（不阻断构建/单测）；非 Windows 上的桌面身份校验天然更弱，生产不使用。
func desktopFileWritable(path string) (bool, error) { return false, nil }

// desktopFileIdentity 是非 Windows 平台的兜底（无 fileID/ChangeTime 信息）。
func desktopFileIdentity(f *os.File) (string, error) {
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d|%d", st.Size(), st.ModTime().UnixNano()), nil
}
