package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
)

func TestDecodeRequest(t *testing.T) {
	line := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_version":1}}`)
	f, err := Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != KindRequest || f.Request.Method != MethodInitialize {
		t.Fatalf("got %+v", f)
	}
	if string(f.Request.ID) != "1" {
		t.Fatalf("id = %s, want 1", f.Request.ID)
	}
}

func TestDecodeNotification(t *testing.T) {
	f, err := Decode([]byte(`{"jsonrpc":"2.0","method":"heartbeat"}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != KindNotification || f.Notification.Method != "heartbeat" {
		t.Fatalf("got %+v", f)
	}
}

func TestDecodeResponse(t *testing.T) {
	f, err := Decode([]byte(`{"jsonrpc":"2.0","id":42,"result":{"ok":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != KindResponse || string(f.Response.ID) != "42" {
		t.Fatalf("got %+v", f)
	}
}

func TestDecodeErrors(t *testing.T) {
	cases := []string{
		`not json`,
		`{"jsonrpc":"1.0","id":1,"method":"x"}`,
		`{"jsonrpc":"2.0"}`, // 无 method 无 id
	}
	for _, c := range cases {
		if _, err := Decode([]byte(c)); !errors.Is(err, ErrInvalidFrame) {
			t.Errorf("Decode(%s) err = %v, want ErrInvalidFrame", c, err)
		}
	}
}

func TestEncodeResultRoundTrip(t *testing.T) {
	resp := NewResult(NewID(7), map[string]int{"n": 1})
	line, err := Encode(resp)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasSuffix(line, []byte("\n")) {
		t.Fatal("encoded frame must end with newline")
	}
	f, err := Decode(line)
	if err != nil {
		t.Fatal(err)
	}
	if f.Kind != KindResponse {
		t.Fatalf("kind = %v", f.Kind)
	}
	var got map[string]int
	if err := json.Unmarshal(f.Response.Result, &got); err != nil {
		t.Fatal(err)
	}
	if got["n"] != 1 {
		t.Fatalf("result = %+v", got)
	}
}

func TestVersionMismatchFrame(t *testing.T) {
	resp := NewError(NewID("x"), CodeVersionMismatch, "want 1", nil)
	if resp.Error == nil || resp.Error.Code != CodeVersionMismatch {
		t.Fatalf("got %+v", resp)
	}
}

func TestInitializeParams(t *testing.T) {
	p := ParseInitializeParams(json.RawMessage(`{"protocol_version":1,"client_info":{"name":"web","version":"0.1"}}`))
	if p.ProtocolVersion != 1 || p.ClientInfo.Name != "web" {
		t.Fatalf("got %+v", p)
	}
	// 空参数不应 panic。
	if got := ParseInitializeParams(nil); got.ProtocolVersion != 0 {
		t.Fatalf("empty params version = %d", got.ProtocolVersion)
	}
}
