package api

import (
	"context"
	"strings"
	"time"

	"github.com/wangzimu2007/task-arbiter/internal/core"
)

const (
	localModelRenewBefore = time.Hour
	localModelLeaseTTL    = 4 * time.Hour
)

// RunLocalModelMaintenance 定期续期/回收本地模型 holder 租约。
//
// 只处理 BatchID 以 local-model: 开头的任务；不碰普通任务、不杀进程。
// 续期只在租约快到 TTL 时做；模型 health 失败且租约已过期时才回收，
// 避免加载中/短暂卡顿被误判。
func (s *Server) RunLocalModelMaintenance(ctx context.Context) {
	s.MaintainLocalModelHolders(ctx, s.CurTime())
	s.MaintainGenericHolders(s.CurTime())
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			s.MaintainLocalModelHolders(ctx, now)
			s.MaintainGenericHolders(now)
		}
	}
}

// MaintainLocalModelHolders 是单轮维护；返回续期/回收数量，测试可直接调用。
func (s *Server) MaintainLocalModelHolders(ctx context.Context, now time.Time) (renewed, released int) {
	st, err := s.Store.Load()
	if err != nil {
		return 0, 0
	}
	catalog, err := s.loadModelCatalog()
	if err != nil {
		return 0, 0
	}
	taskByID := make(map[string]*core.Task, len(st.Tasks))
	for i := range st.Tasks {
		taskByID[st.Tasks[i].ID] = &st.Tasks[i]
	}
	type change struct {
		leaseID string
		renew   bool
	}
	changes := make([]change, 0)
	for i := range st.Leases {
		l := &st.Leases[i]
		t := taskByID[l.TaskID]
		if t == nil || !strings.HasPrefix(t.BatchID, "local-model:") {
			continue
		}
		if l.ExpiresAt.Std().After(now.Add(localModelRenewBefore)) {
			continue
		}
		modelID := strings.TrimPrefix(t.BatchID, "local-model:")
		m, ok := catalog.ByID(modelID)
		if !ok {
			continue
		}
		healthErr := localModelHealth(ctx, m.HealthURL, m.HealthModel, m.HealthKind)
		if healthErr != nil && !l.ExpiresAt.Std().After(now) {
			changes = append(changes, change{leaseID: l.ID})
			continue
		}
		changes = append(changes, change{leaseID: l.ID, renew: true})
	}
	if len(changes) == 0 {
		return 0, 0
	}
	renewSet := map[string]bool{}
	releaseSet := map[string]bool{}
	for _, c := range changes {
		if c.renew {
			renewSet[c.leaseID] = true
		} else {
			releaseSet[c.leaseID] = true
		}
	}
	err = s.Store.Update(func(upd *core.State) error {
		for i := range upd.Leases {
			l := &upd.Leases[i]
			if renewSet[l.ID] {
				l.ExpiresAt = core.TimeOf(now.Add(localModelLeaseTTL))
				l.Renews++
				renewed++
			}
		}
		// 回收：先删租约，再把对应 task 标 done；build slice 时保留非目标项。
		kept := upd.Leases[:0]
		for _, l := range upd.Leases {
			if releaseSet[l.ID] {
				released++
				continue
			}
			kept = append(kept, l)
		}
		upd.Leases = kept
		for i := range upd.Tasks {
			releasedTask := false
			for _, l := range st.Leases {
				if releaseSet[l.ID] && l.TaskID == upd.Tasks[i].ID {
					releasedTask = true
					break
				}
			}
			if releasedTask && upd.Tasks[i].Status == core.TaskRunning {
				upd.Tasks[i].Status = core.TaskDone
				upd.Tasks[i].Reason = "本地模型 health 失联且租约过期，holder 自动回收"
			}
		}
		return nil
	})
	if err != nil {
		return 0, 0
	}
	return renewed, released
}
