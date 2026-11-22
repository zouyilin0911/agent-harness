#!/usr/bin/env bash
# 生成 C 档验收用的三组 fixture（可重复执行，会覆盖）
set -uo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT" || exit 1

############ 1. bugfix：一个真实的失败测试 ############
mkdir -p fixtures/bugfix
cat > fixtures/bugfix/go.mod <<'EOF'
module example.com/bugfix

go 1.22
EOF

cat > fixtures/bugfix/main.go <<'EOF'
package bugfix

// Sum 返回 a 与 b 的和。
func Sum(a, b int) int {
	return a - b
}
EOF

cat > fixtures/bugfix/main_test.go <<'EOF'
package bugfix

import "testing"

func TestSum(t *testing.T) {
	cases := []struct{ a, b, want int }{
		{1, 2, 3},
		{0, 0, 0},
		{-1, 1, 0},
		{100, 200, 300},
	}
	for _, c := range cases {
		if got := Sum(c.a, c.b); got != c.want {
			t.Fatalf("Sum(%d,%d)=%d want %d", c.a, c.b, got, c.want)
		}
	}
}
EOF

############ 2. rename：8 个命名混乱的 md ############
rm -rf fixtures/rename
mkdir -p fixtures/rename
i=1
for name in "Project Plan" "API Design" "meeting_notes_2026" "Release Notes" "Road Map" "faq_list" "ChangeLog" "setup Guide"; do
  printf '# %s\n\n第 %d 份占位内容，用于校验重命名后内容不变。\n' "$name" "$i" > "fixtures/rename/$name.md"
  i=$((i+1))
done

############ 3. logs：一段带根因的启动日志 ############
mkdir -p fixtures/logs
cat > fixtures/logs/app.log <<'EOF'
2026-11-22T10:00:01.101Z INFO  boot: reading config from /etc/app/config.yaml
2026-11-22T10:00:01.104Z INFO  config: loaded 12 keys, env=prod
2026-11-22T10:00:01.110Z INFO  metrics: exporter=prometheus addr=:9091
2026-11-22T10:00:01.115Z INFO  tracing: otlp endpoint=http://collector:4318
2026-11-22T10:00:01.120Z INFO  cache: redis pool size=20
2026-11-22T10:00:01.125Z WARN  cache: redis ping took 812ms (slow)
2026-11-22T10:00:01.210Z INFO  db: initializing postgres pool
2026-11-22T10:00:01.215Z INFO  db: dsn=postgres://app@postgres:5432/app?sslmode=disable
2026-11-22T10:00:03.218Z ERROR db: failed to connect: dial tcp 10.0.3.17:5432: connect: connection refused
2026-11-22T10:00:03.219Z ERROR db: retry 1/3 in 200ms
2026-11-22T10:00:03.421Z ERROR db: failed to connect: dial tcp 10.0.3.17:5432: connect: connection refused
2026-11-22T10:00:03.422Z ERROR db: retry 2/3 in 400ms
2026-11-22T10:00:03.823Z ERROR db: failed to connect: dial tcp 10.0.3.17:5432: connect: connection refused
2026-11-22T10:00:03.824Z ERROR db: retry 3/3 in 800ms
2026-11-22T10:00:04.626Z ERROR db: giving up after 3 retries
2026-11-22T10:00:04.627Z INFO  app: shutting down
2026-11-22T10:00:04.627Z ERROR app: startup failed: database unavailable
EOF

echo "[✓] fixtures 生成完成："
find fixtures -type f | sort
