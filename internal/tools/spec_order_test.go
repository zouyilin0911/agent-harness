package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"
)

// 工具声明是 prompt 前缀的一部分（服务端把它排在 system 之前解析），
// 所以它必须满足两个条件，否则前缀缓存永远对不上：
//  1. 同一份注册顺序，两次构造出来的 JSON 必须逐字节一致；
//  2. 不能把工作目录这类会话级变量写进声明里（否则换个 cwd 就整段失效）。
//
// Codex 就踩过第 1 条的反面：MCP 工具枚举顺序不稳定，每轮都 cache miss（PR #2611）。
func TestBuiltinSpecsAreDeterministic(t *testing.T) {
	hashSpecs := func(root string) (string, []string) {
		t.Helper()
		reg := NewRegistry()
		reg.MustRegister(NewBuiltinSet(root, nil)...)
		specs := reg.Specs()
		data, err := json.Marshal(specs)
		if err != nil {
			t.Fatalf("marshal specs: %v", err)
		}
		sum := sha256.Sum256(data)
		names := make([]string, 0, len(specs))
		for _, s := range specs {
			names = append(names, s.Name)
		}
		return hex.EncodeToString(sum[:]), names
	}

	first, names := hashSpecs("/tmp/ws-a")
	again, _ := hashSpecs("/tmp/ws-a")
	if first != again {
		t.Fatalf("spec hash is not deterministic: %s vs %s", first, again)
	}

	other, _ := hashSpecs("/tmp/ws-b")
	if first != other {
		t.Fatalf("spec hash depends on workDir (cwd leaked into tool declarations): %s vs %s", first, other)
	}

	if len(names) == 0 {
		t.Fatal("no builtin tools registered")
	}
	// 顺序本身也进哈希，这里额外断言它等于切片顺序，便于阅读失败原因。
	for i, want := range names {
		reg := NewRegistry()
		reg.MustRegister(NewBuiltinSet("/tmp/ws-a", nil)...)
		if got := reg.Specs()[i].Name; got != want {
			t.Fatalf("spec order changed at %d: %s != %s", i, got, want)
		}
	}
}
