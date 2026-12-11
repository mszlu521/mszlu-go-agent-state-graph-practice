# Go Agent 状态图与人工审批

此仓库保存课程的完整 Go 实现，包含状态图、SQLite 检查点、审批 CLI 和测试。完成正文操作后，可以在这里对照目录结构、实现和测试结果。

需要 Go 1.23.1 或更新版本，无需 Docker、MySQL 或模型 API Key。克隆仓库后，在项目目录执行 `go test -mod=readonly -count=1 ./...` 和 `go vet -mod=readonly ./...`，可核对独立 CLI 子进程、临时 SQLite 数据库、未知决定和过期审批等测试。再用 `go run . start --db ./stategraph.sqlite --thread demo-001` 创建一个暂停在人工审批前的流程。

关闭 CLI 后，使用 `go run . show --db ./stategraph.sqlite --thread demo-001 --owner learner-a` 检查 checkpoint，再用 `go run . resume --db ./stategraph.sqlite --thread demo-001 --owner operator-01 --decision approve --version 4` 恢复。所有身份、工单、政策和决定都是合成数据；示例不连接模型、真实用户、订单、支付或公网。
