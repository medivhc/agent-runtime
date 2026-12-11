# AGENTS.md — 通用（agent-runtime / fwdstack / certwarden）

Go 项目协作者须知。

## 协作方式

- 每个工作项（W-xx）一个分支 `wNN-<slug>`，从 main 新建
- **只推自己的分支，绝不 push main**；合并由协调者验收后 squash，标题带 W-xx
- 提交信息带 W-xx 前缀

## 技术约定

- Go 1.22+；依赖最小化，新依赖在 issue 里说明理由
- 测试：go test；行为用确定性测试断言
- `go build ./... && go vet ./...` 必须过

## 汇报格式

【进度】<worker> · W-xx · 时间 · 一句话状态

## 硬规则

1. 不直接改 main
2. 设计冲突停下汇报
3. 不提交密钥/凭据
