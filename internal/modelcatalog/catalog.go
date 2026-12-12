// Package modelcatalog 定义本地模型清单（manifest）的加载、校验与分档查询。
//
// 设计边界：
//   - 本包只读文件、不启动/停止任何后端；
//   - 清单描述“模型占用什么资源”，不描述“谁被允许启动”；
//   - 授权与租约由 task-arbiter 的 task/lease/grant 层负责。
package modelcatalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Class 是资源档位，不是参数量。
type Class string

const (
	ClassTiny   Class = "tiny"
	ClassSmall  Class = "small"
	ClassMedium Class = "medium"
	ClassHeavy  Class = "heavy"
)

func (c Class) Valid() bool {
	switch c {
	case ClassTiny, ClassSmall, ClassMedium, ClassHeavy:
		return true
	}
	return false
}

// Context 是一个上下文档位（同一模型可以有多档）。
type Context struct {
	Name       string  `json:"name"`
	MaxContext int     `json:"maxContext"`
	KVCacheGB  float64 `json:"kvCacheGB"`
	VramPeakGB float64 `json:"vramPeakGB"`
}

// Model 是单个本地模型条目。
type Model struct {
	ID           string  `json:"id"`
	DisplayName  string  `json:"displayName"`
	Backend      string  `json:"backend"`
	Class        Class   `json:"class"`
	Managed      bool    `json:"managed"`
	ExclusiveGPU bool    `json:"exclusiveGpu"`
	VramPeakGB   float64 `json:"vramPeakGB"`
	RamPeakGB    float64 `json:"ramPeakGB"`
	FileGB       float64 `json:"fileGB"`
	Port         int     `json:"port"`
	HealthURL    string  `json:"healthUrl"`
	HealthModel  string  `json:"healthModel"`
	// HealthKind 为空=Basalt 式 {loaded,model}；"ollama"= /api/ps 的 models[].name。
	HealthKind string `json:"healthKind,omitempty"`
	// OwnerDomain / Preemptible 只读展示；本轮不做自动让路。
	OwnerDomain      string    `json:"ownerDomain,omitempty"`
	Preemptible      bool      `json:"preemptible,omitempty"`
	StartScript      string    `json:"startScript"`
	StopScript       string    `json:"stopScript"`
	LaunchKind       string    `json:"launchKind"`
	Contexts         []Context `json:"contexts"`
	AllowedCoTasks   []string  `json:"allowedCoTasks"`
	ForbiddenCoTasks []string  `json:"forbiddenCoTasks"`
	Notes            string    `json:"notes"`
}

// ContextByName 返回指定上下文；空名字时返回第一档。
func (m Model) ContextByName(name string) (Context, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		if len(m.Contexts) == 0 {
			return Context{}, false
		}
		return m.Contexts[0], true
	}
	for _, c := range m.Contexts {
		if c.Name == name {
			return c, true
		}
	}
	return Context{}, false
}

// Validate 校验 manifest 的跨字段约束。
func (m Model) Validate() error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("id 不能为空")
	}
	if strings.TrimSpace(m.DisplayName) == "" {
		return fmt.Errorf("%s: displayName 不能为空", m.ID)
	}
	if strings.TrimSpace(m.Backend) == "" {
		return fmt.Errorf("%s: backend 不能为空", m.ID)
	}
	if !m.Class.Valid() {
		return fmt.Errorf("%s: class %q 非法（tiny/small/medium/heavy）", m.ID, m.Class)
	}
	if m.VramPeakGB < 0 || m.RamPeakGB < 0 || m.FileGB < 0 {
		return fmt.Errorf("%s: GB 字段不能为负", m.ID)
	}
	if m.Port < 0 || m.Port > 65535 {
		return fmt.Errorf("%s: port 越界", m.ID)
	}
	if len(m.Contexts) == 0 {
		return fmt.Errorf("%s: 至少需要一个 contexts 档位", m.ID)
	}
	seen := map[string]bool{}
	for _, c := range m.Contexts {
		if strings.TrimSpace(c.Name) == "" {
			return fmt.Errorf("%s: context name 不能为空", m.ID)
		}
		if seen[c.Name] {
			return fmt.Errorf("%s: context %q 重复", m.ID, c.Name)
		}
		seen[c.Name] = true
		if c.MaxContext <= 0 || c.VramPeakGB <= 0 {
			return fmt.Errorf("%s/%s: maxContext/vramPeakGB 必须 > 0", m.ID, c.Name)
		}
		if c.VramPeakGB > m.VramPeakGB+0.001 {
			return fmt.Errorf("%s/%s: context vramPeakGB 不能超过模型级 vramPeakGB", m.ID, c.Name)
		}
	}
	if m.ExclusiveGPU && m.Class == ClassTiny {
		return fmt.Errorf("%s: tiny 档不应声明 exclusiveGpu", m.ID)
	}
	return nil
}

// Catalog 是只读模型清单。
type Catalog struct {
	Dir    string
	Models []Model
	byID   map[string]Model
}

// LoadDir 从目录加载 *.json；文件不存在返回空目录错误由调用方决定是否忽略。
func LoadDir(dir string) (*Catalog, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, fmt.Errorf("模型清单目录为空")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("读取模型清单目录 %s：%w", dir, err)
	}
	c := &Catalog{Dir: dir, byID: map[string]Model{}}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path) //nolint:gosec // path 来自固定模型目录 entries
		if err != nil {
			return nil, fmt.Errorf("读取 %s：%w", path, err)
		}
		var m Model
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("解析 %s：%w", path, err)
		}
		if err := m.Validate(); err != nil {
			return nil, fmt.Errorf("校验 %s：%w", path, err)
		}
		if _, dup := c.byID[m.ID]; dup {
			return nil, fmt.Errorf("模型 id 重复：%s", m.ID)
		}
		c.Models = append(c.Models, m)
		c.byID[m.ID] = m
	}
	sort.Slice(c.Models, func(i, j int) bool { return c.Models[i].ID < c.Models[j].ID })
	return c, nil
}

// ByID 返回模型。
func (c *Catalog) ByID(id string) (Model, bool) {
	if c == nil {
		return Model{}, false
	}
	m, ok := c.byID[strings.TrimSpace(id)]
	return m, ok
}

// IDs 返回排序后的模型 id。
func (c *Catalog) IDs() []string {
	if c == nil {
		return nil
	}
	out := make([]string, 0, len(c.Models))
	for _, m := range c.Models {
		out = append(out, m.ID)
	}
	return out
}
