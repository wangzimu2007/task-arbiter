package timetable

// XLSX 导入防护（T81）：zip 炸弹与超大表。
//
// 背景：xlsx 是 zip 容器，excelize 打开时会**把 XML 条目解压到内存**再解析。
// 一个 100KB 的压缩包可以声明解压后几个 GB（高压缩比），上传接口的 5MB 文件上限
// 挡不住它 —— 服务会先吃掉几 GB 内存再 OOM。所以在把字节交给 excelize 之前，
// 先只读 zip 中央目录（不解压任何条目）做两道判断：
//
//  1. 解压后总大小 > 64MB → 拒绝（正常课表远小于此；模板/手写表格通常 <100KB）；
//  2. 压缩比 > 100:1 → 拒绝（正常 xlsx 内是 XML/文本，压缩比个位数到十几；
//     炸弹动辄 1000:1 以上）。
//
// 压缩比检查有 64KB 起步线：极小的合法 xlsx（几百字节）压缩比统计噪声大，不参与
// 比例判定，只受总大小上限约束。
//
// 拒绝时返回普通 error（不是 panic），HTTP 层统一映射成 400 invalid_param，
// 与「文件损坏/格式不认识」同一口径 —— 导入入口不区分「你传了炸弹」和「文件不合法」，
// 免得把防护阈值细节回显给调用方。

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"

	"github.com/xuri/excelize/v2"
)

const (
	// MaxXLSXUncompressedBytes 是 xlsx 解压后允许的字节上限（64 MiB）。
	MaxXLSXUncompressedBytes uint64 = 64 << 20
	// MaxXLSXCompressionRatio 是允许的最大压缩比（解压后 / 压缩后）。
	MaxXLSXCompressionRatio = 100
	// minXLSXCompressionRatioBytes 是参与压缩比判定的解压后最小体积（64 KiB）。
	minXLSXCompressionRatioBytes uint64 = 64 << 10
	// MaxXLSXRows 是单个工作表允许的最大行数（含表头行）。
	//
	// 为什么还要行数上限：总大小限制只保证「不会一次解压太多」，一个 60MB 的
	// 正常压缩表仍可能是几十万行；逐行解析会把服务卡住几秒。课表导入模板只有
	// 几行，5000 行足够覆盖「一学期整表」，也远大于 MaxBlocks=1000。
	MaxXLSXRows = 5000
)

// errXLSXZipTooLarge 是「解压后超过上限」的哨兵错误（测试可 errors.Is 判断）。
var errXLSXZipTooLarge = errors.New("XLSX 解压后体积超过上限")

// errXLSXCompressionBomb 是「压缩比超过上限」的哨兵错误。
var errXLSXCompressionBomb = errors.New("XLSX 压缩比异常")

// checkXLSXZipSafety 在解压前检查 zip 中央目录，拦截 zip 炸弹。
//
// 返回 nil 表示可以交给 excelize；返回非 nil 表示拒绝导入。
// 不是合法 zip 时返回 nil：那种情况 excelize 会给出「文件损坏或不是 Excel 文件」
// 的原有错误，不在这一层改变既有错误语义（例如用户传了改名成 .xlsx 的 CSV）。
func checkXLSXZipSafety(data []byte) error {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		// 不是 zip（或中央目录损坏）：交给误判为 xlsx 的其它格式路径（excelize 报错），
		// 保持导入入口原有的错误文案。
		return nil
	}
	var totalUncompressed, totalCompressed uint64
	for _, f := range zr.File {
		// 先用「减法比较」防 uint64 回绕：恶意文件可以声明接近 2^64 的条目大小，
		// 直接相加会溢出成小值，反而绕过上限。
		if f.UncompressedSize64 > MaxXLSXUncompressedBytes-totalUncompressed {
			return fmt.Errorf("%w（上限 %d MB）", errXLSXZipTooLarge, MaxXLSXUncompressedBytes>>20)
		}
		totalUncompressed += f.UncompressedSize64
		if f.CompressedSize64 > ^uint64(0)-totalCompressed {
			totalCompressed = ^uint64(0)
		} else {
			totalCompressed += f.CompressedSize64
		}
	}
	if totalCompressed == 0 {
		// 全空 zip（或声明压缩大小为 0）：交给 excelize，它会报「没有工作表」。
		return nil
	}
	if totalUncompressed >= minXLSXCompressionRatioBytes &&
		totalUncompressed/totalCompressed > MaxXLSXCompressionRatio {
		return fmt.Errorf("%w（%d:1，上限 %d:1）", errXLSXCompressionBomb,
			totalUncompressed/totalCompressed, MaxXLSXCompressionRatio)
	}
	return nil
}

// readXLSXRows 流式读取第一个工作表的行，最多读 MaxXLSXRows 行。
//
// 用 Rows 迭代器而不是 GetRows：GetRows 会把整张表一次性摊进内存，行数上限只能在
// 「已经吃完内存」之后才发现；迭代器可以在第 MaxXLSXRows+1 行立刻停止。
func readXLSXRows(data []byte) ([][]string, error) {
	f, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		// 文案与 parseXLSX 原有错误保持一致（用户看到的是「文件损坏或不是 Excel」）。
		return nil, fmt.Errorf("XLSX 打开失败（文件损坏或不是 Excel 文件）：%w", err)
	}
	defer func() { _ = f.Close() }()

	sheets := f.GetSheetList()
	if len(sheets) == 0 {
		return nil, errors.New("XLSX 里没有工作表")
	}
	iter, err := f.Rows(sheets[0])
	if err != nil {
		return nil, fmt.Errorf("读工作表 %q 失败：%w", sheets[0], err)
	}
	defer func() { _ = iter.Close() }()

	rows := make([][]string, 0, 64)
	for iter.Next() {
		if len(rows) >= MaxXLSXRows {
			return nil, fmt.Errorf("XLSX 第一个工作表超过 %d 行（含表头），已拒绝导入", MaxXLSXRows)
		}
		cols, cerr := iter.Columns()
		if cerr != nil {
			return nil, fmt.Errorf("读工作表 %q 失败：%w", sheets[0], cerr)
		}
		rows = append(rows, cols)
	}
	if ierr := iter.Error(); ierr != nil {
		return nil, fmt.Errorf("读工作表 %q 失败：%w", sheets[0], ierr)
	}
	if len(rows) == 0 {
		return nil, errors.New("XLSX 第一个工作表是空的")
	}
	return rows, nil
}
