# ai-agent

一个用 Go 手写的电商售后 AI Agent 学习项目。
当前目标是先跑通「大模型理解意图 → 选择工具 → 本地 Go 函数执行 → 工具结果回传模型 → 生成最终答复」的最小闭环。

> 当前阶段：Day 2 已完成本地 Mock 售后工具；下一步进入 Day 3，把工具定义成 DeepSeek 可识别的 Tool Schema。

## 项目结构

```text
ai-agent/
├── cmd/
│   └── agent/
│       └── main.go              # 程序入口：CLI 交互 + Agent 循环 + RAG 检索
├── internal/
│   ├── agent/
│   │   ├── input.go             # 用户输入：文本消息与结构化动作
│   │   └── action.go            # 确认/取消退款等结构化动作处理
│   ├── config/
│   │   └── config.go            # 读取 configs/config.json
│   ├── db/
│   │   ├── model.go             # 退款申请数据结构与状态常量
│   │   ├── json_store.go        # 通用 JSON 文件存储
│   │   └── refund_repository.go # 退款申请读写
│   ├── llm/
│   │   ├── client.go            # DeepSeek Chat Completions 客户端
│   │   └── embedding.go         # Embedding 客户端
│   ├── rag/                     # 切块、向量缓存与检索
│   ├── service/
│   │   ├── order.go             # 订单查询
│   │   └── refund.go            # 退款状态机：申请、确认、执行、取消、过期
│   ├── tool/
│   │   ├── tool.go              # 工具接口、定义与结果序列化
│   │   ├── registry.go          # 工具注册表与统一执行
│   │   └── tools/               # 具体工具实现
│   │       ├── order.go         # queryOrder
│   │       ├── refund.go        # applyRefund / confirmRefund / cancelRefund
│   │       └── tools_test.go    # 工具流程测试
│   └── utils/                   # 调试输出与退出辅助
├── configs/
│   ├── config.example.json      # 配置模板，可提交
│   └── config.json              # 本地真实配置，已被 .gitignore 忽略
├── .gitignore
├── go.mod
└── README.md
```

## 当前实现

### 1. 工具分层

工具相关代码按职责拆成三层，依赖方向为 `cmd → agent/tool/tools → service → db`：

- `internal/tool`
  - 定义 `Tool` 接口、`FunctionSpec` 等模型侧 Schema 结构。
  - `Registry` 负责注册工具、按名称查找、统一执行，并把 panic 转换成普通错误。
  - `ParseArguments` 负责把模型返回的 JSON 参数解析成具体类型。

- `internal/tool/tools`
  - `queryOrder`：按订单号查询订单和售后状态。
  - `applyRefund`：创建待确认退款申请，不直接退款。
  - `confirmRefund`：用户明确确认后执行退款。
  - `cancelRefund`：取消待确认的退款申请。

- `internal/service`
  - `OrderService`：订单查询，当前为本地 Mock 实现。
  - `RefundService`：退款状态机，负责重复申请拦截、过期判断、确认、执行、取消和失败恢复。

- `internal/db`
  - `JSONStore`：通用 JSON 文件读写，带锁和临时文件原子替换。
  - `RefundRepository`：只做数据读写，不含业务规则。

### 2. 程序入口

`cmd/agent/main.go` 默认进入常驻命令行交互：

1. 启动时创建 `OrderService`、`RefundService` 和工具注册表。
2. 每轮先按需检索 RAG 知识片段，作为临时 system 消息注入。
3. 请求模型；没有 tool_calls 就是最终回答，有 tool_calls 就交给注册表执行。
4. 工具结果回写历史，进入下一轮，最多 `maxAgentRounds` 轮。
5. `/confirm <id>`、`/cancel <id>` 走结构化动作链路，不经过模型意图识别。

### 3. DeepSeek 客户端

`internal/llm/client.go` 使用 Go 标准库 `net/http` 调用：

```text
POST https://api.deepseek.com/chat/completions
```

`Chat` 方法会携带 `tools` 字段，工具定义由 `tool.Registry.Definitions()` 生成。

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
- [x] Day 3：定义 Tool Schema，把工具说明随 `tools` 字段发给 DeepSeek。
- [x] Day 4：解析模型返回的 Tool Call，并做参数校验。
- [x] Day 5：实现 Agent 循环，把工具结果回传模型并继续请求。
- [x] Day 6：增加最大步数、超时和 panic recover。
- [ ] Day 7：完成第一周复盘和电商售后场景说明（复盘文档待补）。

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
