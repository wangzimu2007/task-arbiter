package main

import (
	"fmt"
	"log"

	"github.com/wangzimu2007/task-arbiter/internal/core"
	"github.com/wangzimu2007/task-arbiter/internal/store"
)

// backfillRegistryModes 在服务启动时幂等补 kind=runtime-batch 的空 mode。
// 只写 registry 字段；失败不回滚库，启动失败由调用方决定。
func backfillRegistryModes(db *store.DB) error {
	var names []string
	if err := db.UpdateIf(func(st *core.State) bool {
		names = core.BackfillRegistryModes(st)
		return len(names) > 0
	}); err != nil {
		return fmt.Errorf("补 registry mode 失败：%w", err)
	}
	if len(names) == 0 {
		return nil
	}
	detail := fmt.Sprintf("backfilled mode=background: %v", names)
	if err := db.AppendEvent("registry_mode_backfilled", "arbiter", detail, core.NowRFC3339(core.Now().Std())); err != nil {
		log.Printf("警告：registry mode 回填审计写入失败：%v", err)
	}
	log.Printf("registry mode 回填：%v → background", names)
	return nil
}
