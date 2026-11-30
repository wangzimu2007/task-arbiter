// Package store 负责持久化：SQLite（modernc.org/sqlite，纯 Go 免 cgo）、
// 建表迁移、以及从 v1 的 state.json 导入。
package store
