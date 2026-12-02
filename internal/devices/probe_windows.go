//go:build windows

package devices

import (
	"context"
	"strings"

	"github.com/wangzimu2007/task-arbiter/internal/adapters"
)

// 本文件是 Windows 采集编排：每类探测一个 section（各自超时/失败隔离），
// collect 并发跑完合并；nvidia-smi 走 adapters.RunHidden（隐藏窗口，2s 超时）。
func collectAll(ctx context.Context, adb AdbOptions) Snapshot {
	return collect(ctx, []section{
		{name: "adb", timeout: SectionTimeout, run: func(ctx context.Context, s *Snapshot) error {
			s.ADB = probeAdbForeground(ctx, adb)
			return nil
		}},
		{name: "gpus", timeout: SectionTimeout, run: probeGPUs},
		{name: "disks", timeout: SectionTimeout, run: probeDisks},
		{name: "power", timeout: SectionTimeout, run: probePower},
		{name: "network", timeout: SectionTimeout, run: probeNetwork},
		{name: "session", timeout: SectionTimeout, run: probeSession},
		{name: "virtualization", timeout: SectionTimeout, run: probeVirtualization},
		{name: "security", timeout: SectionTimeout, run: probeSecurity},
		{name: "audio", timeout: SectionTimeout, run: probeAudio},
	})
}

// probeGPUs 枚举 DXGI 适配器并挂上 nvidia-smi 的按卡细节。
//
// 降级链：DXGI 失败 → 用 nvidia-smi 拼最小列表（至少能看到 NVIDIA 卡）；
// 两者都失败 → GPUsAvailable=false + GPUsError（前端显示「不可用」，不显示 0 张卡）。
func probeGPUs(ctx context.Context, s *Snapshot) error {
	gpus, dxgiErr := enumDXGI()
	nv, nvErr := queryNvidia(ctx)
	dup := 0

	if dxgiErr != nil {
		if len(nv) > 0 {
			s.GPUs = nvidiaOnlyGPUs(nv)
			s.GPUsAvailable = true
			s.GPUSource = "nvidia-smi"
			return nil
		}
		msg := cleanError(dxgiErr)
		if nvErr != nil {
			msg += "；nvidia-smi：" + cleanError(nvErr)
		}
		s.GPUsError = msg
		return dxgiErr
	}

	if nvErr == nil && len(nv) > 0 {
		gpus = MatchNvidiaToGPUs(gpus, nv)
		gpus, dup = markDuplicateGPUs(gpus)
	}
	any := false
	for i := range gpus {
		if gpus[i].Available {
			any = true
			break
		}
	}
	s.GPUs = gpus
	s.GPUsAvailable = any
	s.GPUSource = "dxgi"
	s.GPUDuplicates = dup
	if !any {
		s.GPUsError = "DXGI 适配器均不可读"
		return errAllGPUsUnreadable
	}
	return nil
}

// markDuplicateGPUs 标记「同型号重复适配器」，返回重复个数。
//
// 依据：nvidia-smi 的物理卡数量是权威事实。DXGI 在 Hyper-V / WSL GPU 分区或显示
// 复用场景下，会把同一张卡枚举成多条同名适配器；已匹配到 nvidia-smi 细节的那条
// 视为物理卡，同名的其余条目标记 Duplicate（事实仍保留，前端不重复展示）。
// 没有 nvidia-smi 数据时不做任何标记——宁可多列，也不误删真实多卡。
func markDuplicateGPUs(gpus []GPU) ([]GPU, int) {
	type groupStat struct {
		hasNV bool
	}
	stats := map[string]groupStat{}
	for _, g := range gpus {
		if g.Vendor != "nvidia" {
			continue
		}
		key := normalizeGPUName(g.Name)
		st := stats[key]
		if g.NVIDIA != nil && g.NVIDIA.Available {
			st.hasNV = true
		}
		stats[key] = st
	}
	dup := 0
	for i := range gpus {
		g := &gpus[i]
		if g.Vendor != "nvidia" || g.NVIDIA != nil {
			continue
		}
		if stats[normalizeGPUName(g.Name)].hasNV {
			g.Duplicate = true
			dup++
		}
	}
	return gpus, dup
}

// errAllGPUsUnreadable 是「枚举到适配器但每张都读不出描述」的内部错误。
type gpuEnumError string

func (e gpuEnumError) Error() string { return string(e) }

const errAllGPUsUnreadable = gpuEnumError("DXGI 适配器均不可读")

// queryNvidia 调 nvidia-smi 拿按卡细节；没有 nvidia-smi 时返回 error（不影响其它卡/分类）。
//
// 第一次用完整 10 列（含 power.limit）；老驱动不支持该字段会整体报错，退回 9 列。
// 每次调用都受 NvidiaTimeout 限制，并通过 adapters.RunHidden 隐藏窗口执行。
func queryNvidia(ctx context.Context) ([]NvidiaGPU, error) {
	full := []string{
		"--query-gpu=index,name,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw,power.limit,utilization.encoder,utilization.decoder",
		"--format=csv,noheader,nounits",
	}
	if out, err := runNvidia(ctx, full); err == nil {
		if gpus, perr := ParseNvidiaSMI(string(out)); len(gpus) > 0 {
			return gpus, nil
		} else if perr != nil {
			// 列数/内容异常：继续尝试 9 列（可能是驱动把某列合并了）。
			_ = perr
		}
	}
	fallback := []string{
		"--query-gpu=index,name,memory.total,memory.used,utilization.gpu,temperature.gpu,power.draw,utilization.encoder,utilization.decoder",
		"--format=csv,noheader,nounits",
	}
	out, err := runNvidia(ctx, fallback)
	if err != nil {
		return nil, err
	}
	return ParseNvidiaSMIWithoutPowerLimit(string(out))
}

// runNvidia 以 2s 超时隐藏窗口执行 nvidia-smi。
func runNvidia(parent context.Context, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, NvidiaTimeout)
	defer cancel()
	out, err := adapters.RunHidden(ctx, "nvidia-smi", args...)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(out)) == "" {
		return nil, gpuEnumError("nvidia-smi 输出为空")
	}
	return out, nil
}

// probeDisks 枚举本地卷。
func probeDisks(_ context.Context, s *Snapshot) error {
	disks, err := enumDisks()
	if err != nil {
		s.DisksError = cleanError(err)
		return err
	}
	s.Disks, s.DisksAvailable = disks, true
	return nil
}

// probePower 读交流电/电池状态。
func probePower(_ context.Context, s *Snapshot) error {
	p, err := queryPower()
	if err != nil {
		s.Power = Power{Error: cleanError(err)}
		return err
	}
	s.Power = p
	return nil
}

// probeNetwork 枚举网络接口。
func probeNetwork(_ context.Context, s *Snapshot) error {
	n, err := enumNetNetwork()
	if err != nil {
		s.Network = Network{Error: cleanError(err), Adapters: []NetAdapter{}}
		return err
	}
	s.Network = n
	return nil
}

// probeSession 读活动控制台会话状态。
func probeSession(_ context.Context, s *Snapshot) error {
	sess, err := querySession()
	if err != nil {
		s.Session = Session{Error: cleanError(err), DisplayOffKnown: false}
		return err
	}
	s.Session = sess
	return nil
}

// probeVirtualization 读虚拟化能力与运行态。
func probeVirtualization(_ context.Context, s *Snapshot) error {
	v, err := queryVirtualization()
	if err != nil {
		s.Virtualization = Virtualization{Error: cleanError(err)}
		return err
	}
	s.Virtualization = v
	return nil
}

// probeSecurity 读 Defender / Windows Update 活动（保守实现，见 win_misc_windows.go）。
func probeSecurity(_ context.Context, s *Snapshot) error {
	sec, err := querySecurity()
	if err != nil {
		s.Security = Security{Error: cleanError(err)}
		return err
	}
	s.Security = sec
	return nil
}

// probeAudio 是显式「不可用」：T48 不做 WASAPI COM 会话枚举。
//
// 规范允许「拿不到就 unavailable」：这里返回 available=false + 说明，前端显示
// 「不可用」而不是 0 个会话；后续需要时再补 COM（见 docs/DEVICES.md「音频」）。
func probeAudio(_ context.Context, s *Snapshot) error {
	s.Audio = Audio{
		Available:       false,
		Error:           "WASAPI 音频会话枚举未在 T48 实现",
		OutputBusy:      false,
		OutputBusyKnown: false,
		Source:          "unavailable",
	}
	return nil
}
