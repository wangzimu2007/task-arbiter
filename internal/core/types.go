package core

import (
	"encoding/json"
	"time"
)

// Policy 是时间块的策略：free=可用（自动化能跑），busy=保留（要批准）。
type Policy string

const (
	PolicyFree Policy = "free"
	PolicyBusy Policy = "busy"
)

// Block 是时间块，对应 v1 的 calendar（away→free）与 reserved（busy）。
type Block struct {
	ID     string `json:"id"`
	Days   []int  `json:"days"`  // 1=周一 … 7=周日
	Start  string `json:"start"` // "HH:MM"
	End    string `json:"end"`   // "HH:MM"，允许 "24:00"
	Policy Policy `json:"policy"`
	Weeks  string `json:"weeks,omitempty"` // "" / "1-16" / "单周" / "双周"
	Label  string `json:"label,omitempty"`
	// v1 的课表有前后两个缓冲（课前提前进、课后留时间），单字段表达不了，所以分开。
	BufferBefore int    `json:"bufferBefore,omitempty"` // 分钟
	BufferAfter  int    `json:"bufferAfter,omitempty"`  // 分钟
	Source       string `json:"source,omitempty"`       // manual / semester / import / compat
}

// Timetable 是一周的时间表。课表为空时只看 DefaultPolicy。
type Timetable struct {
	Blocks        []Block `json:"blocks"`
	DefaultPolicy Policy  `json:"defaultPolicy"`
	TermStart     string  `json:"termStart,omitempty"` // YYYY-MM-DD，第 1 周周一
}

// Resource 是一个资源槽的容量定义。
type Resource struct {
	Capacity int    `json:"capacity"`
	Label    string `json:"label,omitempty"`
	Color    string `json:"color,omitempty"`
}

// TaskStatus 是任务状态机的取值。
type TaskStatus string

const (
	TaskPending  TaskStatus = "pending"
	TaskApproved TaskStatus = "approved"
	TaskRunning  TaskStatus = "running"
	TaskDone     TaskStatus = "done"
	TaskExpired  TaskStatus = "expired"
)

// Task 对应 v1 /api/tasks 的记录。
type Task struct {
	ID          string         `json:"id"`
	Title       string         `json:"title"`
	Kind        string         `json:"kind"`
	Priority    string         `json:"priority"`
	Manual      bool           `json:"manual"`
	Preapproved bool           `json:"preapproved"`
	Resources   map[string]int `json:"resources"`
	DurationMin int            `json:"durationMin"`
	VramGB      *float64       `json:"vramGB,omitempty"`
	RamGB       *float64       `json:"ramGB,omitempty"`
	Status      TaskStatus     `json:"status"`
	Reason      string         `json:"reason,omitempty"`
	LeaseID     string         `json:"leaseId,omitempty"`
	ApprovedAt  *time.Time     `json:"approvedAt,omitempty"`
	CreatedAt   time.Time      `json:"createdAt"`
	Warnings    []string       `json:"warnings,omitempty"`
}

// YieldRequest 记录"谁在请你让路"。
type YieldRequest struct {
	By      string    `json:"by"`
	ByTitle string    `json:"byTitle"`
	At      time.Time `json:"at"`
}

// Lease 是资源租约。过期后仍占槽直到宽限结束（或持有进程已死）。
type Lease struct {
	ID             string         `json:"id"`
	TaskID         string         `json:"taskId"`
	Title          string         `json:"title"`
	Resources      map[string]int `json:"resources"`
	HolderPID      int            `json:"holderPid,omitempty"`
	StartedAt      time.Time      `json:"startedAt"`
	ExpiresAt      time.Time      `json:"expiresAt"`
	Expired        bool           `json:"expired,omitempty"`
	ExpiredAt      *time.Time     `json:"expiredAt,omitempty"`
	Overrun        bool           `json:"overrun,omitempty"`
	Renews         int            `json:"renews,omitempty"`
	YieldRequested *YieldRequest  `json:"yieldRequested,omitempty"`
}

// DebtState 是恢复令牌的状态。
type DebtState string

const (
	DebtOpen     DebtState = "open"
	DebtRepaying DebtState = "repaying"
)

// DebtResource 描述被借出的资源。
type DebtResource struct {
	Kind     string  `json:"kind"` // vram / ram / service
	AmountGB float64 `json:"amountGB"`
	Backend  string  `json:"backend,omitempty"`
	Model    string  `json:"model,omitempty"`
	Port     int     `json:"port,omitempty"`
	Label    string  `json:"label,omitempty"`
}

// DebtEvent 是令牌传递链上的一环。
type DebtEvent struct {
	At     time.Time `json:"at"`
	Who    string    `json:"who"`
	Action string    `json:"action"`
}

// Debt 是恢复令牌：关掉的资源要还回来。
type Debt struct {
	ID             string          `json:"id"`
	Holder         string          `json:"holder"`
	HolderName     string          `json:"holderName,omitempty"`
	Resource       DebtResource    `json:"resource"`
	Snapshot       json.RawMessage `json:"snapshot,omitempty"`
	State          DebtState       `json:"state"`
	RestoreLeaseID string          `json:"restoreLeaseId,omitempty"`
	Chain          []DebtEvent     `json:"chain,omitempty"`
	CreatedAt      time.Time       `json:"createdAt"`
	Tries          int             `json:"tries,omitempty"`
	RepayRequested bool            `json:"repayRequested,omitempty"`
}

// Protected 是保护名单条目（命中就拒绝关闭）。
type Protected struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Match   string `json:"match"`
	Kind    string `json:"kind,omitempty"`
	Reason  string `json:"reason,omitempty"`
	Enabled bool   `json:"enabled"`
}

// RegistryEntry 是任务登记表的一行。
type RegistryEntry struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	Resources   []string `json:"resources"`
	DurationMin int      `json:"durationMin"`
	Priority    string   `json:"priority"`
	Preapproved bool     `json:"preapproved"`
	Kind        string   `json:"kind,omitempty"`
	Enabled     bool     `json:"enabled"`
}

// Window 是保留/签到窗口的定义（v1 的 reserved / signinWindows）。
type Window struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Days    []int  `json:"days"`
	Start   string `json:"start"`
	End     string `json:"end"`
	Enabled bool   `json:"enabled"`
}

// Settings 是全局设置。
type Settings struct {
	Timezone            string `json:"timezone,omitempty"`
	TermStart           string `json:"termStart,omitempty"`
	DefaultBufferBefore int    `json:"defaultBufferBefore,omitempty"`
	DefaultBufferAfter  int    `json:"defaultBufferAfter,omitempty"`
}

// State 是持久化根对象（v2 用 SQLite 存，这里保留等价结构便于迁移与测试）。
type State struct {
	SchemaVersion int                 `json:"schemaVersion"`
	Settings      Settings            `json:"settings"`
	Resources     map[string]Resource `json:"resources"`
	Tasks         []Task              `json:"tasks"`
	Leases        []Lease             `json:"leases"`
	Debts         []Debt              `json:"debts"`
	Protected     []Protected         `json:"protected"`
	Registry      []RegistryEntry     `json:"registry"`
	Reserved      []Window            `json:"reserved"`
	Calendar      []Block             `json:"calendar"`
	SigninWindows []Window            `json:"signinWindows"`
	Timetable     Timetable           `json:"timetable"`
}
