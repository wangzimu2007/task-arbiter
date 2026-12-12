package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// migrateCmd 是库结构版本迁移/降级命令（T69）。
//
// 与启动时自动迁移的区别：这里可以显式指定目标版本、只看计划（-dry-run）、列出
// 迁移表（-list），用于发布演练与回滚。真正的迁移步骤、事务与备份语义在
// internal/store/migrations.go。
//
// 退出码：0 成功/无需迁移；1 迁移失败；2 参数错误。
func migrateCmd(args []string) {
	fs := flag.NewFlagSet("migrate", flag.ExitOnError)
	dbPath := fs.String("db", defaultDB(), "SQLite 路径")
	to := fs.Int("to", 0, "目标库结构版本（默认当前程序支持版本；小于当前=降级）")
	asJSON := fs.Bool("json", false, "以 JSON 输出迁移报告")
	list := fs.Bool("list", false, "列出程序支持的迁移步骤后退出")
	dryRun := fs.Bool("dry-run", false, "只显示当前版本与迁移计划，不做任何写操作")
	_ = fs.Parse(args)

	os.Exit(runMigrate(*dbPath, *to, *asJSON, *list, *dryRun, os.Stdout))
}

// runMigrate 是 migrate 的实现主体（抽出来便于单测退出码）。
func runMigrate(dbPath string, to int, asJSON, list, dryRun bool, out io.Writer) int {
	if list {
		if asJSON {
			payload := map[string]any{
				"baseline":      store.BaselineVersion,
				"schemaVersion": store.SchemaVersion,
				"migrations":    store.SchemaMigrations(),
			}
			enc := json.NewEncoder(out)
			enc.SetEscapeHTML(false)
			enc.SetIndent("", "  ")
			if err := enc.Encode(payload); err != nil {
				fmt.Fprintf(out, "FAIL 输出 JSON 失败：%v\n", err)
				return 1
			}
			return 0
		}
		fmt.Fprintf(out, "基线版本：v%d，当前支持版本：v%d\n", store.BaselineVersion, store.SchemaVersion)
		for _, m := range store.SchemaMigrations() {
			down := "无降级"
			if m.HasDown {
				down = "支持降级"
			}
			fmt.Fprintf(out, "  v%d → v%d  %-24s %s\n", m.Version-1, m.Version, m.Name, down)
		}
		return 0
	}

	target := to
	if target == 0 {
		target = store.SchemaVersion
	}
	if target < store.BaselineVersion || target > store.SchemaVersion {
		fmt.Fprintf(out, "FAIL 目标版本 v%d 超出支持范围 v%d..v%d\n",
			target, store.BaselineVersion, store.SchemaVersion)
		return 2
	}

	if dryRun {
		current, err := peekSchemaVersion(dbPath)
		if err != nil {
			fmt.Fprintf(out, "FAIL 读取库结构版本失败：%v\n", err)
			return 1
		}
		from := current
		if from == 0 {
			from = store.BaselineVersion // 新库会先建基线
		}
		steps, err := store.MigrationPlan(from, target)
		if err != nil {
			fmt.Fprintf(out, "FAIL 无法生成迁移计划：%v\n", err)
			return 1
		}
		if asJSON {
			return printMigrateJSON(out, map[string]any{
				"path":   dbPath,
				"from":   from,
				"to":     target,
				"steps":  steps,
				"dryRun": true,
				"noop":   len(steps) == 0,
			})
		}
		fmt.Fprintf(out, "迁移计划：v%d → v%d（dry-run，不写库）\n", from, target)
		if len(steps) == 0 {
			fmt.Fprintln(out, "  无需迁移（已处于目标版本）")
			return 0
		}
		for _, s := range steps {
			fmt.Fprintf(out, "  %-4s v%d  %s\n", s.Direction, s.Version, s.Name)
		}
		return 0
	}

	// SkipMigrations：先只建基线、看清当前版本，再显式 MigrateTo（避免 Open 擅自改库，
	// 也避免 -to 1 的降级被 Open 提前做了却拿不到报告）。
	db, err := store.OpenWithOptions(dbPath, store.OpenOptions{SkipMigrations: true})
	if err != nil {
		fmt.Fprintf(out, "FAIL 打开库失败：%v\n", err)
		return 1
	}
	if _, verr := db.StoredSchemaVersion(); verr != nil {
		_ = db.Close()
		fmt.Fprintf(out, "FAIL 读取库结构版本失败：%v\n", verr)
		return 1
	}
	rep, merr := db.MigrateTo(target)
	cerr := db.Close()
	if merr != nil {
		fmt.Fprintf(out, "FAIL 迁移失败：%v\n", merr)
		if rep != nil && rep.Backup != "" {
			fmt.Fprintf(out, "变更前备份：%s\n", rep.Backup)
		}
		return 1
	}
	if cerr != nil {
		fmt.Fprintf(out, "FAIL 关闭库失败：%v\n", cerr)
		return 1
	}

	if asJSON {
		stepList := rep.Steps
		if stepList == nil {
			stepList = []store.MigrationStep{}
		}
		return printMigrateJSON(out, map[string]any{
			"path":   rep.Path,
			"from":   rep.From,
			"to":     rep.To,
			"steps":  stepList,
			"backup": rep.Backup,
			"noop":   rep.Noop,
		})
	}
	fmt.Fprintf(out, "库结构：v%d → v%d", rep.From, rep.To)
	if rep.Noop {
		fmt.Fprintln(out, "（无需迁移）")
		return 0
	}
	fmt.Fprintln(out)
	for _, s := range rep.Steps {
		fmt.Fprintf(out, "  %-4s v%d  %s\n", s.Direction, s.Version, s.Name)
	}
	if rep.Backup != "" {
		fmt.Fprintf(out, "变更前备份：%s\n", rep.Backup)
	}
	fmt.Fprintln(out, "OK")
	return 0
}

// printMigrateJSON 输出一份 JSON；失败返回 1。
func printMigrateJSON(out io.Writer, payload map[string]any) int {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(payload); err != nil {
		fmt.Fprintf(out, "FAIL 输出 JSON 失败：%v\n", err)
		return 1
	}
	return 0
}

// peekSchemaVersion 只读探测库结构版本；文件不存在返回 0（将按新库处理），
// 不会创建任何文件（store.OpenReadOnly 的语义）。
func peekSchemaVersion(dbPath string) (int, error) {
	if _, err := os.Stat(dbPath); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}
	db, err := store.OpenReadOnly(dbPath)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return db.StoredSchemaVersion()
}
