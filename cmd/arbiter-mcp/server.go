package main

// MCP stdio 协议层：按行读 JSON-RPC 2.0，逐行响应。
//
// 传输约定（DSH / MCP stdio）：**一行一条 JSON-RPC 2.0 消息，\n 分隔**，UTF-8，
// 不带 Content-Length 头。stdout 只能出现协议消息；日志一律走 stderr（-debug）。
//
// 支持的方法：
//   initialize              → protocolVersion / capabilities.tools / serverInfo
//   notifications/initialized（以及任何不带 id 的通知）→ 不响应
//   ping                    → {}
//   tools/list              → 全量工具清单（不按档位过滤）
//   tools/call              → {content:[{type:"text",text:…}], isError?}
//   其它                    → -32601 Method not found
//
// 错误码沿用 JSON-RPC 2.0：-32700 解析失败 / -32602 参数非法 / -32601 方法不存在。

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

const (
	jsonrpcVersion  = "2.0"
	protocolVersion = "2024-11-05"
	serverName      = "arbiter"

	// maxRequestBytes 是单行请求上限：MCP 消息都很小，超过这个量级一定是坏输入。
	maxRequestBytes = 8 << 20

	// JSON-RPC 2.0 错误码。
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
)

// rpcRequest 是一条 JSON-RPC 请求/通知。
//
// ID 用 json.RawMessage：字符串 id、数字 id 都要原样回显；nil（字段缺失）= 通知，
// 按 JSON-RPC 规定不响应（包括未知方法）。
type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// rpcError 是 JSON-RPC 错误对象。
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// Server 是 MCP 协议处理器。
type Server struct {
	client *Client
	// logf 非空时把日志写 stderr（由 -debug 打开）。
	logf func(format string, args ...any)
}

// debugf 在 -debug 时打一行日志。
func (s *Server) debugf(format string, args ...any) {
	if s.logf != nil {
		s.logf(format, args...)
	}
}

// Serve 跑 stdio 主循环：逐行读请求、逐行写响应，直到输入 EOF。
//
// 为什么用 bufio.Reader.ReadBytes 而不是 Scanner：Scanner 有单条 token 上限
// （默认 64KB），一封大请求会被静默截断；这里自己控制上限，超限回 -32600。
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	reader := bufio.NewReaderSize(in, 1<<16)
	writer := bufio.NewWriter(out)

	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			trimmed := strings.TrimSpace(string(line))
			if trimmed != "" {
				resp := s.handleLine([]byte(trimmed))
				if len(resp) > 0 {
					if _, werr := writer.Write(resp); werr != nil {
						return werr
					}
					if werr := writer.WriteByte('\n'); werr != nil {
						return werr
					}
					// 逐条 flush：客户端可能一次只发一条就等响应（不能攒着）。
					if werr := writer.Flush(); werr != nil {
						return werr
					}
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// handleLine 处理一行输入，返回要写回的一行响应；通知/超长输入返回 nil。
func (s *Server) handleLine(line []byte) []byte {
	if len(line) > maxRequestBytes {
		return mustMarshal(errorResponse(nil, codeInvalidRequest,
			fmt.Sprintf("请求超过 %d 字节上限", maxRequestBytes), nil))
	}

	var req rpcRequest
	if err := json.Unmarshal(line, &req); err != nil {
		s.debugf("解析失败：%v", err)
		return mustMarshal(errorResponse(nil, codeParseError, "Parse error: "+err.Error(), nil))
	}

	// 没有 id 字段 = 通知：JSON-RPC 规定不响应（包括未知方法、参数错误）。
	if req.ID == nil {
		s.debugf("通知：%s", req.Method)
		return nil
	}

	result, rerr := s.dispatch(&req)
	if rerr != nil {
		return mustMarshal(errorResponse(req.ID, rerr.Code, rerr.Message, rerr.Data))
	}
	return mustMarshal(resultResponse(req.ID, result))
}

// dispatch 分发请求，返回 result 或 JSON-RPC 错误。
func (s *Server) dispatch(req *rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": serverName, "version": version},
		}, nil

	case "ping":
		// MCP 规定 ping 返回空对象。
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": toolList()}, nil

	case "tools/call":
		return s.callTool(req.Params)

	case "notifications/initialized":
		// 带 id 的 initialized 是异常用法，回空结果不报错（宽容处理）。
		return map[string]any{}, nil
	}

	return nil, &rpcError{Code: codeMethodNotFound, Message: "Method not found: " + req.Method}
}

// callTool 执行 tools/call。
func (s *Server) callTool(rawParams json.RawMessage) (any, *rpcError) {
	var params struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if len(rawParams) > 0 {
		if err := json.Unmarshal(rawParams, &params); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "params 不是合法对象：" + err.Error()}
		}
	}
	if strings.TrimSpace(params.Name) == "" {
		return nil, &rpcError{Code: codeInvalidParams, Message: "tools/call 缺少 name"}
	}
	t, ok := toolByName(params.Name)
	if !ok {
		return nil, &rpcError{
			Code:    codeInvalidParams,
			Message: "未知工具：" + params.Name,
			Data:    toolNames(),
		}
	}
	if params.Arguments == nil {
		params.Arguments = map[string]any{}
	}
	if err := validateArgs(t.InputSchema, params.Arguments); err != nil {
		return nil, &rpcError{Code: codeInvalidParams, Message: "参数错误（" + t.Name + "）：" + err.Error()}
	}

	s.debugf("调用工具：%s", t.Name)
	text, isError, err := t.Run(context.Background(), s.client, params.Arguments)
	if err != nil {
		// 工具运行期失败（连不上服务 / 语义校验失败）也按 MCP 约定走工具结果，
		// 而不是 JSON-RPC 错误：客户端据此展示「工具调用失败」并让模型决定下一步。
		text, isError = err.Error(), true
	}
	result := map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
	}
	if isError {
		result["isError"] = true
	}
	return result, nil
}

// toolNames 返回工具名列表（给未知工具的错误 data）。
func toolNames() []string {
	out := make([]string, 0, len(tools))
	for _, t := range tools {
		out = append(out, t.Name)
	}
	return out
}

// resultResponse 构造成功响应。
func resultResponse(id json.RawMessage, result any) map[string]any {
	return map[string]any{"jsonrpc": jsonrpcVersion, "id": id, "result": result}
}

// errorResponse 构造错误响应（id 为 nil 时按 JSON-RPC 写 null）。
func errorResponse(id json.RawMessage, code int, message string, data any) map[string]any {
	return map[string]any{
		"jsonrpc": jsonrpcVersion,
		"id":      id,
		"error":   &rpcError{Code: code, Message: message, Data: data},
	}
}

// mustMarshal 序列化协议响应；失败只能是程序 bug（结构体里有不可编码值），
// 这时回一条固定的内部错误，不让进程崩掉、也不让 stdout 出现半截 JSON。
func mustMarshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		return []byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32603,"message":"internal error: 响应序列化失败"}}`)
	}
	return data
}
