// Package eval 是回放驱动的回归评测：把一次真实 run 的事件当金标准，
// 用录下来的模型回复重放，比较新旧代码在步数、工具调用、token、缓存、错误上的差异。
//
// 相关入口：
//   - TraceFromEvents / LoadTrace：事件 → 指标（录制与重放共用同一口径）；
//   - RecordedTurns + ReplayProvider：按顺序回放模型回复，不访问网络；
//   - Compare：带容差的金标准比对（步数、工具序列与参数、token、命中率、错误）；
//   - Case.Run：在临时工作区里重放一个用例（`cases/<name>/case.json`）。
//
// CLI：`harness -eval ./cases`（第一次用 `-eval -eval-update` 生成 golden.json）。
// 录制需要 `-record`，因为 llm.response 默认只记 content_len / tool_calls 计数。
package eval
