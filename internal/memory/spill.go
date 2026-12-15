package memory

// 工具结果外置（spill）：超阈值的内容落 blob，上下文里只留头尾与指针。

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/zouyilin0911/agent-harness/internal/blob"
)

const (
	// SpillHeadBytes / SpillTailBytes 是预览保留的头尾字节数。
	SpillHeadBytes = 4096
	SpillTailBytes = 1024
	// spillMarkerReserve 是给指针文案预留的空间（实际约 90 字节）。
	spillMarkerReserve = 140
)

// Spill 把超限的工具结果落到 blob，返回放回上下文的预览。
//
// 语义：
//   - store 为 nil 或内容不超限：原样返回（id 为空，changed=false）；
//   - 超限且落盘成功：返回 head + 指针 + tail 的预览（长度不超过 limit）；
//   - 落盘失败：退回普通截断，保证主流程不被磁盘问题拖死。
func Spill(store *blob.Store, content string, limit int) (out string, id string, changed bool) {
	if limit <= 0 {
		limit = 6000
	}
	if len(content) <= limit {
		return content, "", false
	}
	if store == nil {
		clipped, _ := ClipToolResult(content, limit)
		return clipped, "", true
	}

	blobID, err := store.Put([]byte(content))
	if err != nil {
		clipped, _ := ClipToolResult(content, limit)
		return clipped, "", true
	}

	budget := limit - spillMarkerReserve
	if budget < 200 {
		// 阈值小到放不下头尾时，只能截断——但至少保留指针。
		marker := fmt.Sprintf("\n... [%d bytes omitted; read_blob id=%s]\n", len(content), blobID)
		keep := limit - len(marker)
		if keep < 0 {
			keep = 0
		}
		return headUTF8(content, keep) + marker, blobID, true
	}

	headLen := budget * 3 / 4
	if headLen > SpillHeadBytes {
		headLen = SpillHeadBytes
	}
	tailLen := budget - headLen
	if tailLen > SpillTailBytes {
		tailLen = SpillTailBytes
	}

	head := headUTF8(content, headLen)
	tail := tailUTF8(content, tailLen)
	omitted := len(content) - len(head) - len(tail)
	marker := fmt.Sprintf("\n... [%d bytes omitted; full output: read_blob id=%s]\n", omitted, blobID)
	return head + marker + tail, blobID, true
}

// headUTF8 取前 n 字节，必要时回退到 rune 边界。
func headUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// tailUTF8 取后 n 字节，必要时前移到 rune 边界。
func tailUTF8(s string, n int) string {
	if n >= len(s) {
		return s
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}

// SpillMarkerID 从预览里解析 blob id（测试与排错用）。
func SpillMarkerID(preview string) string {
	const key = "read_blob id="
	idx := strings.Index(preview, key)
	if idx < 0 {
		return ""
	}
	rest := preview[idx+len(key):]
	end := strings.IndexAny(rest, "]\n ")
	if end < 0 {
		end = len(rest)
	}
	id := rest[:end]
	if blob.ValidID(id) {
		return id
	}
	return ""
}
