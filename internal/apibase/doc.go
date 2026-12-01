// Package apibase 是 HTTP 层的共享基座：依赖容器（Server）、JSON 写回、
// 状态变更事务（WithState）、请求体解析（Decode）与几处共用计算（账本、耗时）。
//
// 领域处理器（tasks / calendar / admin 等）留在 internal/api；基座**不** import
// internal/api，也不 import 任何领域包，避免循环依赖。基座只依赖 internal/core、
// internal/store 与标准库。
package apibase
