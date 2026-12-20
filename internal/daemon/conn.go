package daemon

import (
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

// Conn 是传输无关的帧连接。WS / TCP / stdio 各自适配。
type Conn interface {
	ReadFrame() (protocol.Frame, error)
	WriteResponse(protocol.Response) error
	WriteNotification(protocol.Notification) error
	Close() error
}

// LineSource 是一行 JSONL 的来源（Decode 会自行 trim）。
type LineSource interface {
	ReadLine() ([]byte, error)
}

// ByteSink 是字节写入目标。
type ByteSink interface {
	Write([]byte) (int, error)
}

// JSONLConn 把行源 + 字节汇适配成 Conn（JSONL over 任意传输）。
// 写操作加 mutex：turn 通知来自独立 goroutine，与请求响应并发。
type JSONLConn struct {
	src     LineSource
	sink    ByteSink
	writeMu sync.Mutex
}

func NewJSONLConn(src LineSource, sink ByteSink) *JSONLConn {
	return &JSONLConn{src: src, sink: sink}
}

func (c *JSONLConn) ReadFrame() (protocol.Frame, error) {
	for {
		line, err := c.src.ReadLine()
		if err != nil {
			return protocol.Frame{}, err
		}
		if len(line) == 0 {
			continue
		}
		return protocol.Decode(line)
	}
}

func (c *JSONLConn) WriteResponse(resp protocol.Response) error {
	return c.write(resp)
}

func (c *JSONLConn) WriteNotification(n protocol.Notification) error {
	return c.write(n)
}

func (c *JSONLConn) write(v any) error {
	line, err := protocol.Encode(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.sink.Write(line)
	return err
}

func (c *JSONLConn) Close() error { return nil }
