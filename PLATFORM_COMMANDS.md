# 跨平台运行命令

需要 Go 1.23.1 或更高版本。Windows 使用 PowerShell，macOS 使用 zsh，Linux 使用 bash。首次构建需要 Go module proxy 或完整依赖缓存。

## 测试

```text
go test -count=1 ./...
go vet ./...
go test -run 'TestReopens|TestApproves' ./...
```

## CLI 演练

Windows PowerShell：

```powershell
$db = Join-Path $PWD 'stategraph.sqlite'
go run . start --db $db --thread demo-001 --owner learner-a
go run . show --db $db --thread demo-001 --owner learner-a
go run . resume --db $db --thread demo-001 --owner operator-01 --decision approve --version 4
Remove-Item -LiteralPath $db -Force -ErrorAction SilentlyContinue
```

macOS zsh / Linux bash：

```bash
db="$PWD/stategraph.sqlite"
go run . start --db "$db" --thread demo-001 --owner learner-a
go run . show --db "$db" --thread demo-001 --owner learner-a
go run . resume --db "$db" --thread demo-001 --owner operator-01 --decision approve --version 4
rm -f "$db" "$db-shm" "$db-wal"
```

`start` 应停在 `WAITING_REVIEW`，`show` 可以在关闭并重新打开进程后读取同一状态，正确版本的 `resume` 应得到 `DONE`。固定 owner/操作员字符串只是本机 fixture，不是认证。

## 拒绝无效决定并恢复

使用全新的临时目录，确认无效审批没有改变状态后再提交有效决定。

Windows PowerShell：

```powershell
$retryWork = Join-Path ([IO.Path]::GetTempPath()) ('go-state-retry-' + [guid]::NewGuid().ToString('N'))
New-Item -ItemType Directory -Path $retryWork | Out-Null
$retryDb = Join-Path $retryWork 'stategraph.sqlite'
go run . start --db $retryDb --thread retry-001 --owner learner-a
go run . resume --db $retryDb --thread retry-001 --owner operator-01 --decision refund --version 4
go run . show --db $retryDb --thread retry-001 --owner learner-a
go run . resume --db $retryDb --thread retry-001 --owner operator-01 --decision approve --version 3
go run . show --db $retryDb --thread retry-001 --owner learner-a
go run . resume --db $retryDb --thread retry-001 --owner operator-01 --decision approve --version 4
```

macOS zsh / Linux bash：

```bash
retry_work="$(mktemp -d)"
retry_db="$retry_work/stategraph.sqlite"
go run . start --db "$retry_db" --thread retry-001 --owner learner-a
go run . resume --db "$retry_db" --thread retry-001 --owner operator-01 --decision refund --version 4
go run . show --db "$retry_db" --thread retry-001 --owner learner-a
go run . resume --db "$retry_db" --thread retry-001 --owner operator-01 --decision approve --version 3
go run . show --db "$retry_db" --thread retry-001 --owner learner-a
go run . resume --db "$retry_db" --thread retry-001 --owner operator-01 --decision approve --version 4
```

无效决定命令会返回非零退出码和 `INVALID_DECISION`；随后 `show` 仍应显示 `WAITING_REVIEW`、版本 `4`。再用版本 `3` 审批会返回 `STALE_VERSION`，仍不能推进状态或增加事件。最后使用版本 `4` 才会得到 `DONE`、版本 `5`。测试会比较无效/过期请求前后的事件数量。
