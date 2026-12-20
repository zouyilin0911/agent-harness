package daemon

// 最小 RFC6455 WebSocket 服务端：只够前端 WsTransport 用（文本帧 + JSONL）。
// 用标准库实现，避免引入外部依赖；分片/二进制/扩展不在 v1 范围。

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/zouyilin0911/agent-harness/internal/protocol"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

var errWSClosed = errors.New("ws: connection closed")

// ServeWS 在 path 上提供 WebSocket 升级；每个连接回调 handle(connID, wsConn)。
// 函数阻塞直到 listener 关闭。
func ServeWS(listener net.Listener, path string, handle func(connID string, c Conn)) error {
	mux := http.NewServeMux()
	mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
		ws, err := upgrade(w, r)
		if err != nil {
			return // upgrade 已写错误响应
		}
		defer ws.Close()
		handle(ws.RemoteAddr(), ws)
	})
	return http.Serve(listener, mux)
}

// wsConn 实现 daemon.Conn，帧载荷是 UTF-8 文本（一行 JSONL）。
type wsConn struct {
	conn    net.Conn
	br      *bufio.Reader
	writeMu sync.Mutex
}

func upgrade(w http.ResponseWriter, r *http.Request) (*wsConn, error) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		!strings.EqualFold(r.Header.Get("Connection"), "upgrade") {
		http.Error(w, "not a websocket upgrade", http.StatusBadRequest)
		return nil, errors.New("ws: not an upgrade request")
	}
	// 防御 CSWSH：浏览器对 WS 会带 Origin，恶意站点页面连本机 daemon 时
	// Origin 是外部域名，必须拒绝。无 Origin 是非浏览器客户端（CLI attach / 冒烟脚本），放行。
	// "null" 是 file:// 打开前端的合法来源（README 文档化的用法），同样放行。
	if origin := r.Header.Get("Origin"); origin != "" && origin != "null" {
		if !isLoopbackOrigin(origin) {
			http.Error(w, "forbidden origin", http.StatusForbidden)
			return nil, errors.New("ws: forbidden origin")
		}
	}
	key := r.Header.Get("Sec-WebSocket-Key")
	if key == "" {
		http.Error(w, "missing Sec-WebSocket-Key", http.StatusBadRequest)
		return nil, errors.New("ws: missing key")
	}
	h := sha1.Sum([]byte(key + wsGUID))
	accept := base64.StdEncoding.EncodeToString(h[:])

	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack not supported", http.StatusInternalServerError)
		return nil, errors.New("ws: hijack unsupported")
	}
	conn, bufrw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := bufrw.WriteString(resp); err != nil {
		conn.Close()
		return nil, err
	}
	if err := bufrw.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return &wsConn{conn: conn, br: bufrw.Reader}, nil
}

// isLoopbackOrigin 判断 Origin 是否来自本机（含任意端口）。
// 用 url.Parse 而非字符串前缀，避免 "http://127.0.0.1.evil.com" 绕过。
func isLoopbackOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func (w *wsConn) RemoteAddr() string { return w.conn.RemoteAddr().String() }

func (w *wsConn) ReadFrame() (protocol.Frame, error) {
	payload, err := w.readMessage()
	if err != nil {
		return protocol.Frame{}, err
	}
	return protocol.Decode(payload)
}

func (w *wsConn) WriteResponse(resp protocol.Response) error {
	line, err := protocol.Encode(resp)
	if err != nil {
		return err
	}
	return w.writeText(line)
}

func (w *wsConn) WriteNotification(n protocol.Notification) error {
	line, err := protocol.Encode(n)
	if err != nil {
		return err
	}
	return w.writeText(line)
}

func (w *wsConn) Close() error { return w.conn.Close() }

// readMessage 读一个完整文本消息。v1 不接受分片：前端发的是单行 JSON。
func (w *wsConn) readMessage() ([]byte, error) {
	for {
		b1, err := w.br.ReadByte()
		if err != nil {
			return nil, err
		}
		fin := b1&0x80 != 0
		opcode := b1 & 0x0f
		b2, err := w.br.ReadByte()
		if err != nil {
			return nil, err
		}
		masked := b2&0x80 != 0
		length := uint64(b2 & 0x7f)
		switch length {
		case 126:
			var b [2]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return nil, err
			}
			length = uint64(binary.BigEndian.Uint16(b[:]))
		case 127:
			var b [8]byte
			if _, err := io.ReadFull(w.br, b[:]); err != nil {
				return nil, err
			}
			length = binary.BigEndian.Uint64(b[:])
		}
		var mask [4]byte
		if masked {
			if _, err := io.ReadFull(w.br, mask[:]); err != nil {
				return nil, err
			}
		}
		if length > 8*1024*1024 {
			return nil, fmt.Errorf("ws: frame too large: %d", length)
		}
		payload := make([]byte, length)
		if _, err := io.ReadFull(w.br, payload); err != nil {
			return nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= mask[i%4]
			}
		}
		switch opcode {
		case 0x1: // text
			if !fin {
				return nil, errors.New("ws: fragmented text not supported")
			}
			return payload, nil
		case 0x8: // close
			return nil, errWSClosed
		case 0x9: // ping → pong
			_ = w.writeFrame(0xA, payload)
			continue
		case 0xA: // pong
			continue
		default:
			return nil, fmt.Errorf("ws: unsupported opcode 0x%x", opcode)
		}
	}
}

func (w *wsConn) writeText(payload []byte) error { return w.writeFrame(0x1, payload) }

func (w *wsConn) writeFrame(opcode byte, payload []byte) error {
	n := len(payload)
	var header []byte
	switch {
	case n < 126:
		header = []byte{0x80 | opcode, byte(n)}
	case n < 65536:
		header = make([]byte, 4)
		header[0] = 0x80 | opcode
		header[1] = 126
		binary.BigEndian.PutUint16(header[2:], uint16(n))
	default:
		header = make([]byte, 10)
		header[0] = 0x80 | opcode
		header[1] = 127
		binary.BigEndian.PutUint64(header[2:], uint64(n))
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if _, err := w.conn.Write(header); err != nil {
		return err
	}
	_, err := w.conn.Write(payload)
	return err
}
