// Package telemetry 是可选的可观测性出口（L6）：trace、成本归因、Langfuse/OTLP。
//
// 现状：占位包。当前的 events.jsonl（事实源）、calls.jsonl（每步调用）
// 与 app.log（人读）已覆盖基本观测，本包只在下面两种情况才实现：
//
//   - 接入 Langfuse / OTLP，需要跨 run 聚合与 trace 关联；
//   - 需要按任务/工具做成本归因（当前只有 run 级 usage）。
//
// 刻意不提前抽象：没有第二个消费者之前，多一层只会增加调用链。
// 见 docs/architecture-v0.2.md §9 与 docs/TODO.md。
package telemetry
