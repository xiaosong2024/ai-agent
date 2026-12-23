# ai-agent

一个用 Go 手写的电商售后 AI Agent 学习项目。
当前目标是先跑通「大模型理解意图 → 选择工具 → 本地 Go 函数执行 → 工具结果回传模型 → 生成最终答复」的最小闭环。

> 当前阶段：Day 2 已完成本地 Mock 售后工具；下一步进入 Day 3，把工具定义成 DeepSeek 可识别的 Tool Schema。

## 项目结构

```text
ai-agent/
├── cmd/
│   └── agent/
│       └── main.go              # 程序入口；当前临时调用 Mock 工具
├── internal/
│   ├── config/
│   │   └── config.go            # 读取 configs/config.json
│   ├── llm/
│   │   └── client.go            # DeepSeek Chat Completions 最小客户端
│   └── tool/
│       └── aftersale.go         # 订单查询、退款受理 Mock 工具
├── configs/
│   ├── config.example.json      # 配置模板，可提交
│   └── config.json              # 本地真实配置，已被 .gitignore 忽略
├── .gitignore
├── go.mod
└── README.md
```

## 当前实现

### 1. 本地 Mock 工具

`internal/tool/aftersale.go` 提供两个工具函数：

- `QueryOrder(orderID string) (Order, error)`
  - 根据订单号查询 Mock 订单和售后状态。
  - 当前支持订单号：`S0123`。
  - 返回字段包括订单号、状态、商品、金额、售后状态、是否可退款、退款原因。

- `ApplyRefund(req RefundRequest) (RefundResult, error)`
  - 接收订单号、退款金额和退款原因。
  - 做基础非空和金额校验。
  - 只模拟退款受理，不连接真实数据库，也不真实打款。

- `PrintJSON(data any)`
  - 使用 `encoding/json` 把结构体格式化为缩进 JSON，方便终端查看。

### 2. 程序入口

`cmd/agent/main.go` 当前默认调用 `queryOrder()`：

1. 查询 `S0123` 订单。
2. 打印订单 JSON。
3. 调用 `ApplyRefund` 提交一笔 Mock 退款申请。
4. 打印退款受理结果 JSON。

原来的 DeepSeek 对话入口 `run()` 已保留，但当前没有在 `main()` 中启用。

### 3. DeepSeek 客户端

`internal/llm/client.go` 使用 Go 标准库 `net/http` 调用：

```text
POST https://api.deepseek.com/chat/completions
```

当前 `Chat` 方法只发送 `model` 和 `messages`，还没有携带 `tools` 字段。Day 3 会在这里增加 Tool Schema 请求结构。

## 环境要求

- Go 1.23.6 或更高版本
- 可访问 DeepSeek API 的网络环境
- 本地配置文件：`configs/config.json`

检查 Go 版本：

```powershell
go version
```

## 快速开始

### 1. 准备配置

复制配置模板：

```powershell
Copy-Item .\configs\config.example.json .\configs\config.json
```

然后把 `configs/config.json` 中的 `api_key` 替换为自己的 DeepSeek API Key：

```json
{
  "deepseek": {
    "api_key": "sk-your-deepseek-api-key",
    "base_url": "https://api.deepseek.com",
    "model": "deepseek-chat"
  }
}
```

`configs/config.json` 已在 `.gitignore` 中，不应提交到 Git。

### 2. 运行 Day 2 Mock 工具

在项目根目录执行：

```powershell
go run .\cmd\agent\main.go
```

预期会看到两部分输出：

- `=== 订单查询结果 ===`：`S0123` 的 Mock 订单和售后状态。
- `=== 退款受理结果 ===`：Mock 退款受理编号、状态和提示信息。

### 3. 运行旧版 DeepSeek 对话入口

当前 `main()` 没有调用 `run()`。如需恢复最小对话测试，可临时把 `main()` 改为：

```go
func main() {
    if err := run(); err != nil {
        panic(err)
    }
}
```

然后执行：

```powershell
go run .\cmd\agent\main.go
```

## 安全注意事项

- 不要把真实 API Key 写进源码、README、聊天记录或 Git 提交。
- `configs/config.json` 已被忽略；提交前仍应执行 `git status` 确认。
- 如果 Key 曾出现在聊天、截图、日志或公开仓库中，应到 DeepSeek 平台吊销并重新生成。
- 后续优先使用环境变量或本地配置文件注入 Key，不要在终端命令中长期明文传递。
- 当前退款函数只是 Mock，不能用于真实退款；接入真实业务前必须补充权限校验、幂等控制、状态持久化和审计日志。

## 学习路线

- [x] Day 1：Go 最小程序调用 DeepSeek，跑通模型对话。
- [x] Day 2：编写 `queryOrder` 和 `applyRefund` 本地 Mock 工具。
- [ ] Day 3：定义 Tool Schema，把工具说明随 `tools` 字段发给 DeepSeek。
- [ ] Day 4：解析模型返回的 Tool Call，并做参数校验。
- [ ] Day 5：实现 Agent 循环，把工具结果回传模型并继续请求。
- [ ] Day 6：增加最大步数、超时和 panic recover。
- [ ] Day 7：完成第一周复盘和电商售后场景说明。

## 核心概念

- **Tool Schema**：告诉模型有哪些工具、工具名、参数类型、是否必填和工具用途。
- **Tool Call**：模型返回的工具调用指令，包含工具名和 JSON 参数；模型本身不执行代码。
- **Tool Result**：Go 工具函数执行后返回给模型的结果。
- **Function Calling / Tool Calling**：当前项目主线，让模型能够选择并调用本地 Go 函数。
- **MCP**：Model Context Protocol，是后续可选的标准化工具协议；当前 Day 2 阶段不需要先引入。

## 第二周 RAG：本地切块与向量缓存

当前第二周采用最小本地 RAG 方案：不使用第三方向量数据库，先把知识切块落盘，再调用 Embedding API 生成向量并缓存到本地 JSON。

知识库目录：

```text
knowledge/
```

### 1. 本地切块

执行切块：

```powershell
go run ./cmd/agent chunk
```

默认输出：

```text
knowledge/.cache/chunks.json
```

可选参数：

```powershell
go run ./cmd/agent chunk -dir knowledge -out knowledge/.cache/chunks.json -size 500 -overlap 80
```

`chunks.json` 保存每个文本块的 `id`、`source_file`、`store_id`、`section`、`content`、`content_hash` 和元数据。

### 2. 生成向量缓存

先在 `configs/config.json` 中填写 `embedding` 配置：

```json
{
  "embedding": {
    "api_key": "your-embedding-api-key",
    "base_url": "https://open.bigmodel.cn/api/paas/v4",
    "model": "embedding-3",
    "dimension": 1024,
    "batch_size": 16
  }
}
```

然后执行：

```powershell
go run ./cmd/agent embed
```

默认输入和输出：

```text
输入：knowledge/.cache/chunks.json
输出：knowledge/.cache/chunks.embeddings.json
```

可选参数：

```powershell
go run ./cmd/agent embed -in knowledge/.cache/chunks.json -out knowledge/.cache/chunks.embeddings.json -config configs/config.json
```

`chunks.embeddings.json` 通过 `chunk_id` 与 `chunks.json` 关联，保存模型名、维度、内容哈希和向量数组。主服务后续启动时只读取该缓存到内存，不要求每次启动都重新调用 Embedding API。

### 3. 查看切块统计

```powershell
go run ./cmd/agent check
```

也可以按门店过滤：

```powershell
go run ./cmd/agent check -store STORE_001
```

### 4. 本地 Top-K 检索

向量缓存生成后，可以使用 `search` 命令验证检索效果。该命令会对用户问题生成查询向量，在内存中计算余弦相似度，返回 Top-K chunk 的分数、来源、章节和正文片段：

```powershell
go run ./cmd/agent search "配送费怎么收？"
```

默认返回 5 条结果，也可以指定 Top-K：

```powershell
go run ./cmd/agent search "配送费怎么收？" -topk 3
```

当前版本按单店铺处理，检索阶段不做 `store_id` 过滤；`store_id` 只作为 chunk 元数据保留。

## 下一步

第二周当前主线是把本地检索结果接入 DeepSeek Chat Completions：先把 Top-K chunk 的正文、来源和章节拼装到 `user` 消息中，再用 `system` 消息约束模型只依据资料回答；资料不足时返回兜底话术，不编造政策。

第一周的 `queryOrder` 和 `applyRefund` 工具仍保留在 Agent Loop 中；后续接入 RAG 回答时，高风险退款、补餐等动作仍必须经过用户明确确认和后端校验。
