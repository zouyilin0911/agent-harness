package daemon

import "testing"

// TestIsLoopbackOrigin 回归 P1-2：只放行本机来源，防 CSWSH。
// 尤其要挡住 "http://127.0.0.1.evil.com" 这类前缀伪装的域名。
func TestIsLoopbackOrigin(t *testing.T) {
	allowed := []string{
		"http://127.0.0.1:5173",
		"http://localhost:5173",
		"https://127.0.0.1",
		"http://[::1]:8080",
	}
	for _, raw := range allowed {
		if !isLoopbackOrigin(raw) {
			t.Errorf("origin %q should be allowed", raw)
		}
	}
	denied := []string{
		"http://127.0.0.1.evil.com",
		"https://evil.com",
		"http://localhost.evil.com:80",
		"ftp://127.0.0.1",
		"not a url",
		"",
	}
	for _, raw := range denied {
		if isLoopbackOrigin(raw) {
			t.Errorf("origin %q should be denied", raw)
		}
	}
}
