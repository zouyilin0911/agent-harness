// Package protocol 实现 Harness App Protocol v1 的 JSON-RPC 2.0 帧编解码。
//
// 契约真源：docs/protocol-v1.md。本包只做帧层（信封、错误码、能力协商），
// 不绑定传输（WS / TCP / stdio），也不解释业务方法——方法分发在 internal/daemon。
// 保持 Go 1.18 兼容（不引入 errors.Join 等新 API）。
package protocol

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Version 是协议主版本；不一致返回 ErrVersion。
const Version = 1

// 错误码（对齐 protocol-v1 §7）。
const (
	CodeVersionMismatch int = -32000
	CodeThreadNotFound  int = -32001
	CodeNotInitialized  int = -32002
	CodePathOutside     int = -32003
	CodeTicketInvalid   int = -32004
	CodeLeaseConflict   int = -32005
	CodeInvalidRequest  int = -32600
	CodeMethodNotFound  int = -32601
	CodeInternal        int = -32603
)

// 预定义错误，便于 errors.Is 判断。
var (
	ErrVersion      = errors.New("protocol: version mismatch")
	ErrNotInit      = errors.New("protocol: not initialized")
	ErrMethod       = errors.New("protocol: method not found")
	ErrInvalidFrame = errors.New("protocol: invalid frame")
)

// ID 是 JSON-RPC 请求 id：可以是数字或字符串，用 RawMessage 原样保留以便回显。
type ID json.RawMessage

// MarshalJSON 让 ID 编码为原始 JSON 值（数字/字符串），而不是 base64 字节串。
func (id ID) MarshalJSON() ([]byte, error) {
	if len(id) == 0 {
		return []byte("null"), nil
	}
	return []byte(id), nil
}

// UnmarshalJSON 原样保留 id 的 JSON 表示。
func (id *ID) UnmarshalJSON(b []byte) error {
	*id = append((*id)[:0], b...)
	return nil
}

// NewID 从任意可 JSON 编码的值构造 id。
func NewID(v any) ID {
	b, _ := json.Marshal(v)
	return ID(b)
}

// String 返回 id 的稳定文本表示，用于 map key 与日志。
func (id ID) String() string {
	if len(id) == 0 {
		return ""
	}
	return string(id)
}

// Request 是 C→S 请求或 S→C 反向请求（两者都用这个结构）。
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response 是成功或错误响应。
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      ID              `json:"id"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// Error 是 JSON-RPC error 对象。
type Error struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *Error) Error() string { return fmt.Sprintf("rpc error %d: %s", e.Code, e.Message) }

// Notification 是无 id 的通知（单向）。
type Notification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Frame 是解码后的一帧：四选一（request / response / notification / error response）。
// 用分类字段而不是接口，便于类型断言和 JSON 往返。
type Frame struct {
	Kind         FrameKind
	Request      *Request
	Response     *Response
	Notification *Notification
}

type FrameKind int

const (
	KindUnknown FrameKind = iota
	KindRequest
	KindResponse
	KindNotification
)

// Decode 解析一行 JSONL 帧。
//
// 判定顺序：有 method 且无 id → 通知；有 method 且有 id → 请求；
// 无 method 且有 id → 响应；其余为非法帧。
func Decode(line []byte) (Frame, error) {
	trimmed := bytes.TrimSpace(line)
	if len(trimmed) == 0 {
		return Frame{}, ErrInvalidFrame
	}
	var probe struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
	}
	if err := json.Unmarshal(trimmed, &probe); err != nil {
		return Frame{}, fmt.Errorf("%w: %v", ErrInvalidFrame, err)
	}
	if probe.JSONRPC != "2.0" {
		return Frame{}, fmt.Errorf("%w: jsonrpc must be 2.0", ErrInvalidFrame)
	}
	hasID := len(bytes.TrimSpace(probe.ID)) > 0 && string(bytes.TrimSpace(probe.ID)) != "null"
	if probe.Method != "" {
		var req Request
		if err := json.Unmarshal(trimmed, &req); err != nil {
			return Frame{}, fmt.Errorf("%w: %v", ErrInvalidFrame, err)
		}
		if hasID {
			return Frame{Kind: KindRequest, Request: &req}, nil
		}
		return Frame{Kind: KindNotification, Notification: &Notification{
			JSONRPC: req.JSONRPC, Method: req.Method, Params: req.Params,
		}}, nil
	}
	if hasID {
		var resp Response
		if err := json.Unmarshal(trimmed, &resp); err != nil {
			return Frame{}, fmt.Errorf("%w: %v", ErrInvalidFrame, err)
		}
		return Frame{Kind: KindResponse, Response: &resp}, nil
	}
	return Frame{}, fmt.Errorf("%w: frame has neither method nor id", ErrInvalidFrame)
}

// Encode 把任意帧对象编码为一行 JSONL（带换行）。
func Encode(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// NewResult 构造成功响应。
func NewResult(id ID, result any) Response {
	b, _ := json.Marshal(result)
	return Response{JSONRPC: "2.0", ID: id, Result: b}
}

// NewError 构造错误响应。
func NewError(id ID, code int, message string, data any) Response {
	var raw json.RawMessage
	if data != nil {
		raw, _ = json.Marshal(data)
	}
	return Response{JSONRPC: "2.0", ID: id, Error: &Error{Code: code, Message: message, Data: raw}}
}

// NewNotification 构造通知。
func NewNotification(method string, params any) Notification {
	var raw json.RawMessage
	if params != nil {
		raw, _ = json.Marshal(params)
	}
	return Notification{JSONRPC: "2.0", Method: method, Params: raw}
}

// ReadLine 从 reader 读一行（带半行缓冲由调用方的 bufio.Reader 负责）。
// 单独抽出便于测试与替换传输。
func ReadLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(strings.TrimSpace(string(line))) == 0 && errors.Is(err, io.EOF) {
		return nil, io.EOF
	}
	return line, nil
}
