// Package main 是程序入口。
// 当前阶段：默认进入 Agent 循环，先注入 RAG 知识上下文，再由模型决定是否调用工具。
// 需要复盘旧阶段时，可在 main 中切换入口。
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"ai-agent/internal/config"
	"ai-agent/internal/llm"
	"ai-agent/internal/tool"
)

const (
	// agentRAGTopK 是默认 Agent 闭环中注入的知识片段数量。
	agentRAGTopK = 4

	// agentRAGMaxChars 限制每个知识片段注入到 Prompt 中的最大字符数，
	// 避免单个超长 chunk 挤占模型上下文。
	agentRAGMaxChars = 1200
)

const (
	// maxAgentRounds 限制 Agent 循环最多调用模型的轮数，避免模型持续返回 tool_calls 造成死循环。
	maxAgentRounds = 10

	// maxToolRetries 限制同一个工具调用失败后的修正次数。
	// 第一次失败后允许模型根据错误信息重新生成参数，最多再重试两次。
	maxToolRetries = 5

	// agentTotalTimeout 限制整个 Agent 闭环的最长执行时间，包含多轮模型请求和本地工具执行。
	agentTotalTimeout = 2 * time.Minute
)

// citationPattern 提取模型回答中的 [1]、[2] 等引用编号。
var citationPattern = regexp.MustCompile(`\[(\d{1,3})\]`)

// Citation 是返回给调用方的来源引用。
//
// 当前阶段只做“编号到检索结果”的映射，不校验引用内容是否真的支持回答。
type Citation struct {
	Index       int     `json:"index"`
	ChunkID     string  `json:"chunk_id"`
	SourceFile  string  `json:"source_file"`
	SourceTitle string  `json:"source_title,omitempty"`
	Section     string  `json:"section,omitempty"`
	Score       float64 `json:"score"`
}

// AgentResult 是 Agent Loop 的最终结构化结果。
type AgentResult struct {
	Answer    string     `json:"answer"`
	Citations []Citation `json:"citations"`
}

// main 是 cmd/agent 的程序入口。
//
// 命令路由：
//   - 无参数：运行固定问题的最小 RAG 问答演示；
//   - chunk：扫描 knowledge/ 并生成本地 chunks.json；
//   - embed：读取 chunks.json，调用 Embedding API 并生成向量缓存；
//   - check：读取并统计 chunks.json；
//   - search：生成问题向量并检索 Top-K chunk；
//   - help/-h/--help：输出用法。
func main() {
	// 有子命令时进入第二周 RAG 工具入口；没有参数时保留第一周 Agent 闭环演示。
	// 这样可以在同一个 cmd/agent 入口中同时兼容学习阶段演示和知识库切块命令。
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "chunk":
			// chunk：扫描 knowledge/，本地切块并写入 chunks.json，不调用 Embedding。
			// 它会把原始 Markdown 文档切分成目标大小约 500 字符的 chunk，保存到
			// C:\Users\zws\Doubao\projects\ai-agent\knowledge\.cache\chunks.json
			if err := runChunkCommand(os.Args[2:]); err != nil {
				fmt.Println("本地切块失败：", err)
				os.Exit(1)
			}
			return
		case "embed":
			// embed：读取 chunks.json，调用 Embedding API，并把向量写入本地缓存。
			// 它会读取 knowledge/.cache/chunks.json，分批调用 embedding 接口，转换成向量后保存到
			// C:\Users\zws\Doubao\projects\ai-agent\knowledge\.cache\chunks.embeddings.json
			if err := runEmbedChunks(os.Args[2:]); err != nil {
				fmt.Println("生成向量缓存失败：", err)
				os.Exit(1)
			}
			return
		case "check":
			// check：只读 chunks.json，统计总数、门店分布和来源文件分布。
			if err := runCheckCommand(os.Args[2:]); err != nil {
				fmt.Println("读取切块文件失败：", err)
				os.Exit(1)
			}
			return
		case "search":
			// search：读取 chunks 和向量缓存，对问题生成向量并输出 Top-K 检索结果。
			if err := runSearchCommand(os.Args[2:]); err != nil {
				fmt.Println("本地检索失败：", err)
				os.Exit(1)
			}
			return
		case "help", "-h", "--help":
			printUsage()
			return
		default:
			fmt.Printf("未知命令：%s\n\n", os.Args[1])
			printUsage()
			os.Exit(2)
		}
	}

	//Day 1 调试时取消下面注释，即可运行普通 DeepSeek API 请求演示。
	//if err := runDay1ChatDemo(); err != nil {
	//	fmt.Println("Day 1 演示失败：", err)
	//}

	// Day 2 调试时取消下面注释，即可运行本地 Mock 工具演示。
	// if err := runMockToolsDemo(); err != nil {
	// 	fmt.Println("Day 2 演示失败：", err)
	// }

	// Day 3 / Day 4 调试时取消下面注释，只请求模型并解析 tool_calls，不执行工具、不回传结果。
	// if err := runToolSchemaDemo(); err != nil {
	// 	fmt.Println("Tool Schema 演示失败：", err)
	// }

	// 默认进入 Agent 循环：先注入 RAG 知识上下文，再由模型决定是否调用工具。
	if err := runAgentLoopDemo(); err != nil {
		fmt.Println("Agent 闭环演示失败：", err)
	}
}

// printUsage 输出命令行帮助。
// 这里只列出当前已经实现的命令，避免把尚未实现的 Embedding/RAG 命令写成可用功能。
func printUsage() {
	fmt.Println("用法：")
	fmt.Println("  go run ./cmd/agent                 运行带 RAG 上下文的 Agent 闭环")
	fmt.Println("  go run ./cmd/agent chunk           扫描 knowledge/ 并生成本地 chunks.json")
	fmt.Println("  go run ./cmd/agent embed           读取 chunks.json 并生成 chunks.embeddings.json")
	fmt.Println("  go run ./cmd/agent check           读取并统计 knowledge/.cache/chunks.json")
	fmt.Println("  go run ./cmd/agent search <问题>    检索 Top-K 知识片段")
	fmt.Println("  go run ./cmd/agent chunk -dir knowledge -out knowledge/.cache/chunks.json")
	fmt.Println("  go run ./cmd/agent embed -in knowledge/.cache/chunks.json -out knowledge/.cache/chunks.embeddings.json")
}

// runChunkCommand 是第二周 RAG 的第一阶段：只做本地切块和元数据落盘。
// 后续 embedding 生成会在独立 embed 命令中读取 chunks.json，再写回向量缓存。
func runChunkCommand(args []string) error {
	// 第一段：初始化切块参数。默认值来自 config 包，命令行参数只覆盖用户显式传入的项。
	opts := config.ChunkOptions{
		KnowledgeDir: config.DefaultKnowledgeDir,
		OutputPath:   config.DefaultChunkOutPath,
		ChunkSize:    config.DefaultChunkSize,
		Overlap:      config.DefaultChunkOverlap,
	}

	// 第二段：解析 chunk 子命令参数。每个 flag 后面必须跟一个值；当前参数较少，因此手写解析，便于学习。
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-dir", "--dir":
			// 覆盖知识库扫描目录。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			opts.KnowledgeDir = args[i+1]
			i++
		case "-out", "--out":
			// 覆盖 chunks.json 的输出路径。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			opts.OutputPath = args[i+1]
			i++
		case "-size", "--size":
			// 覆盖单个 chunk 的目标字符数，并把字符串转成整数。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			v, err := strconv.Atoi(args[i+1])
			if err != nil {
				return fmt.Errorf("chunk size 必须是整数: %w", err)
			}
			opts.ChunkSize = v
			i++
		case "-overlap", "--overlap":
			// 覆盖相邻 chunk 的重叠字符数。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			v, err := strconv.Atoi(args[i+1])
			if err != nil {
				return fmt.Errorf("overlap 必须是整数: %w", err)
			}
			opts.Overlap = v
			i++
		default:
			// 未识别的参数直接失败，避免静默忽略拼写错误。
			return fmt.Errorf("未知参数：%s", arg)
		}
	}

	// 第三段：调用配置包中的切块器完成文件扫描、文本切分、元数据生成和 JSON 落盘。
	summary, err := config.BuildChunks(opts)
	if err != nil {
		return err
	}

	// 第四段：打印本次切块结果，方便在终端确认文件数、chunk 数和门店分布。
	fmt.Println("========== 本地切块完成 ==========")
	fmt.Printf("知识库目录：%s\n", summary.KnowledgeDir)
	fmt.Printf("输出文件：%s\n", summary.OutputPath)
	fmt.Printf("Markdown 文件数：%d\n", summary.TotalFiles)
	fmt.Printf("Chunk 总数：%d\n", summary.TotalChunks)
	fmt.Println("按 store_id 统计：")
	for storeID, count := range summary.StoreCounts {
		fmt.Printf("  %s: %d\n", storeID, count)
	}
	return nil
}

// runEmbedChunks 是第二周 RAG 的第二阶段：为 chunks.json 中的每个 chunk 生成向量并缓存。
//
// 它只负责“离线生成缓存”，不负责主服务检索。主服务后续启动时应读取 chunks.embeddings.json，
// 而不是每次启动都重新调用 Embedding API。
func runEmbedChunks(args []string) error {
	// 第一段：设置默认输入、输出和配置路径。默认值与 chunk 阶段保持一致，命令行参数可临时覆盖。
	chunkPath := config.DefaultChunkOutPath
	outputPath := config.DefaultEmbeddingOutPath
	configPath := config.DefaultPath

	// 第二段：解析 embed 子命令参数，允许临时指定 chunks.json、向量缓存和配置文件。
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-in", "--in":
			// 指定输入的 chunks.json。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			chunkPath = args[i+1]
			i++
		case "-out", "--out":
			// 指定向量缓存输出文件。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			outputPath = args[i+1]
			i++
		case "-config", "--config":
			// 指定 JSON 配置文件。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			configPath = args[i+1]
			i++
		default:
			// 未识别参数直接失败，避免路径被静默忽略。
			return fmt.Errorf("未知参数：%s", arg)
		}
	}

	// 第三段：读取配置。embed 命令只需要 Embedding 配置，因此使用 LoadConfig 只解析文件，
	// 不强制要求 DeepSeek Key；真正调用 DeepSeek Chat 的主服务仍使用 config.Load。
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return err
	}
	if cfg.Embedding.APIKey == "" || cfg.Embedding.BaseURL == "" || cfg.Embedding.Model == "" {
		return fmt.Errorf("配置文件 embedding 段不完整，请参考 configs/config.example.json 填写 api_key、base_url、model")
	}

	// 第四段：读取本地切块文件。没有 chunks.json 时应先执行 chunk，而不是直接调用 Embedding。
	chunkFile, err := config.LoadChunks(chunkPath)
	if err != nil {
		return err
	}
	if len(chunkFile.Chunks) == 0 {
		return fmt.Errorf("chunks.json 中没有 chunk，无需生成向量：%s", chunkPath)
	}

	// 第五段：把每个 chunk 的正文整理成 Embedding 输入数组。
	// 第一版直接使用 Content；后续如果发现标题、来源、门店信息能提升检索效果，
	// 可以在这里改成“标题 + 正文”的拼接文本，但要同步保证缓存哈希口径一致。
	texts := make([]string, 0, len(chunkFile.Chunks))
	for _, chunk := range chunkFile.Chunks {
		texts = append(texts, chunk.Content)
	}

	// 这里的texts 是按照chunk大小得到的，包含所有文本content内容的东西

	// 第六段：根据配置创建 OpenAI 兼容的 Embedding 客户端。
	client := llm.NewEmbeddingClient(llm.EmbeddingOptions{
		APIKey:    cfg.Embedding.APIKey,
		BaseURL:   cfg.Embedding.BaseURL,
		Model:     cfg.Embedding.Model,
		Dimension: cfg.Embedding.Dimension,
		BatchSize: cfg.Embedding.BatchSize,
		Timeout:   60 * time.Second,
	})

	// 第七段：打印本次任务的关键参数，方便确认读取的是哪个文件、使用哪个模型。
	fmt.Println("========== 开始生成向量缓存 ==========")
	fmt.Printf("Chunks 文件：%s\n", chunkPath)
	fmt.Printf("输出文件：%s\n", outputPath)
	fmt.Printf("Embedding 模型：%s\n", cfg.Embedding.Model)
	fmt.Printf("Chunk 总数：%d\n", len(chunkFile.Chunks))

	// 第八段：使用带超时的上下文调用 Embedding，避免网络异常时命令无限等待。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	vectors, err := client.Embed(ctx, texts)
	if err != nil {
		return err
	}

	// 第九段：把 chunk 元数据和向量按顺序组装成缓存记录，再原子写入 JSON 文件。
	records, err := config.BuildEmbeddingRecords(
		chunkFile.Chunks,
		vectors,
		cfg.Embedding.Model,
		cfg.Embedding.Dimension,
	)
	if err != nil {
		return err
	}
	if err := config.WriteEmbeddingFile(outputPath, cfg.Embedding.Model, cfg.Embedding.Dimension, records); err != nil {
		return err
	}

	// 第十段：输出成功结果和缓存路径，方便后续主服务读取。
	fmt.Println("向量缓存生成完成")
	fmt.Printf("已写入记录数：%d\n", len(records))
	fmt.Printf("输出路径：%s\n", outputPath)
	return nil
}

// runCheckCommand 只读取 chunks.json，不调用 Embedding API。
func runCheckCommand(args []string) error {
	// 第一段：设置默认读取路径和门店过滤条件；-in 可临时检查其他 chunks.json。
	path := config.DefaultChunkOutPath
	storeID := ""

	// 第二段：解析 check 子命令参数。
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-in", "--in":
			// 指定要统计的切块文件。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			path = args[i+1]
			i++
		case "-store", "--store":
			// 指定只统计某个门店的 chunk。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			storeID = args[i+1]
			i++
		default:
			// 未识别参数直接失败。
			return fmt.Errorf("未知参数：%s", arg)
		}
	}

	// 第三段：只加载本地 JSON，不调用模型或 Embedding API。
	file, err := config.LoadChunks(path)
	if err != nil {
		return err
	}

	// 第四段：先按门店过滤，再统计过滤后的 chunk，方便检查门店隔离是否生效。
	chunks := config.FilterChunksByStore(file.Chunks, storeID)
	fmt.Println("========== 本地切块文件 ==========")
	fmt.Printf("文件：%s\n", path)
	fmt.Printf("文件内 chunk 总数：%d\n", file.TotalChunks)
	fmt.Printf("当前过滤后 chunk 数：%d\n", len(chunks))
	if storeID != "" {
		fmt.Printf("store_id 过滤：%s\n", storeID)
	}

	// 第五段：统计门店分布和来源文件分布，帮助判断哪些资料被切块、是否有文件未被扫描。
	storeCounts := make(map[string]int)
	sourceCounts := make(map[string]int)
	for _, chunk := range chunks {
		storeCounts[chunk.StoreID]++
		sourceCounts[chunk.SourceFile]++
	}

	// 第六段：输出门店维度统计。
	fmt.Println("按 store_id 统计：")
	for id, count := range storeCounts {
		fmt.Printf("  %s: %d\n", id, count)
	}

	// 第七段：输出来源文件维度统计。
	fmt.Println("按来源文件统计：")
	for source, count := range sourceCounts {
		fmt.Printf("  %s: %d\n", source, count)
	}
	return nil
}

// runSearchCommand 是第二周 RAG 的检索调试入口。
//
// 它只负责加载本地缓存、生成查询向量、执行 Top-K 检索并打印结果，
// 不调用 DeepSeek Chat，方便单独验证相似度和 chunk 回查是否正确。
func runSearchCommand(args []string) error {
	// 第一段：设置默认缓存路径、配置路径和 Top-K 数量；命令行参数可临时覆盖。
	chunkPath := config.DefaultChunkOutPath
	embeddingPath := config.DefaultEmbeddingOutPath
	configPath := config.DefaultPath
	topK := config.DefaultTopK

	// 第二段：解析 search 子命令参数。问题本身作为位置参数传入，例如 search "配送费怎么收？"。
	queryParts := make([]string, 0, 1)
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-in", "--in":
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			chunkPath = args[i+1]
			i++
		case "-embeddings", "--embeddings":
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			embeddingPath = args[i+1]
			i++
		case "-config", "--config":
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			configPath = args[i+1]
			i++
		case "-topk", "--topk":
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			v, err := strconv.Atoi(args[i+1])
			if err != nil {
				return fmt.Errorf("topk 必须是整数: %w", err)
			}
			topK = v
			i++
		default:
			// 非 flag 参数全部视为问题文本，支持用户直接传入带空格的一句话。
			queryParts = append(queryParts, arg)
		}
	}

	// 第三段：校验问题文本。没有问题时直接提示用法，避免发起无意义的 Embedding 请求。
	query := strings.TrimSpace(strings.Join(queryParts, " "))
	if query == "" {
		return fmt.Errorf("请提供检索问题，例如：go run ./cmd/agent search \"配送费怎么收？\"")
	}

	// 第四段：读取 Embedding 配置。search 只需要 Embedding 服务，不强制要求 DeepSeek Key。
	cfg, err := config.LoadConfig(configPath)
	if err != nil {
		return err
	}
	if cfg.Embedding.APIKey == "" || cfg.Embedding.BaseURL == "" || cfg.Embedding.Model == "" {
		return fmt.Errorf("配置文件 embedding 段不完整，请参考 configs/config.example.json 填写 api_key、base_url、model")
	}

	// 第五段：创建查询向量客户端和本地检索器。检索器内部会加载 chunks 与向量缓存并建立索引。
	embedder := llm.NewEmbeddingClient(llm.EmbeddingOptions{
		APIKey:    cfg.Embedding.APIKey,
		BaseURL:   cfg.Embedding.BaseURL,
		Model:     cfg.Embedding.Model,
		Dimension: cfg.Embedding.Dimension,
		BatchSize: cfg.Embedding.BatchSize,
		Timeout:   60 * time.Second,
	})
	retriever, err := config.NewRetriever(chunkPath, embeddingPath, embedder)
	if err != nil {
		return err
	}

	// 第六段：使用带超时的上下文执行检索，避免 Embedding 网络异常时命令无限等待。
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	results, err := retriever.Search(ctx, query, topK)
	if err != nil {
		return err
	}

	// 第七段：打印检索结果。正文只展示前若干字符，完整正文仍保留在 chunks.json 中。
	fmt.Println("========== 本地 RAG 检索结果 ==========")
	fmt.Printf("问题：%s\n", query)
	fmt.Printf("Top-K：%d\n", topK)
	fmt.Printf("命中数量：%d\n", len(results))
	if len(results) == 0 {
		fmt.Println("没有命中可用 chunk，建议检查向量缓存、Embedding 维度或问题表述。")
		return nil
	}

	for i, result := range results {
		fmt.Printf("\n[%d] 相似度：%.6f\n", i+1, result.Score)
		fmt.Printf("chunk_id：%s\n", result.ChunkID)
		fmt.Printf("来源：%s\n", result.SourceFile)
		if result.SourceTitle != "" {
			fmt.Printf("标题：%s\n", result.SourceTitle)
		}
		if result.Section != "" {
			fmt.Printf("章节：%s\n", result.Section)
		}
		if result.StoreID != "" {
			fmt.Printf("store_id：%s\n", result.StoreID)
		}
		preview := strings.ReplaceAll(result.Content, "\n", " ")
		if len([]rune(preview)) > 240 {
			preview = string([]rune(preview)[:240]) + "..."
		}
		fmt.Printf("正文片段：%s\n", preview)
	}
	return nil
}

// runDay1ChatDemo 保留 Day 1 的最小链路：
// 加载配置 → 创建 DeepSeek 客户端 → 发送一条普通对话 → 打印模型回复。
// 这里不携带 tools，也不执行本地工具。
//
// 当前 main 的无参数入口默认运行 runAgentLoopDemo；本函数主要用于单独学习和对照。
func runDay1ChatDemo() error {
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}

	client := llm.NewClient(llm.Options{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
	})

	day1Content := "你好，用一句话介绍你自己。"
	resp, err := client.Chat(context.Background(), llm.ChatRequest{
		Messages: []llm.Message{
			{
				Role:    "user",
				Content: &day1Content,
			},
		},
	})
	if err != nil {
		return err
	}

	fmt.Println("========== Day 1：普通 DeepSeek API 请求 ==========")
	fmt.Println(resp.Content)
	return nil
}

// runMockToolsDemo 演示 Day 2 的两个本地工具函数。
// 这里只调用 Mock 实现，不连接真实订单库，也不执行真实退款。
// 它不经过大模型，适合先验证 QueryOrder 和 ApplyRefund 本身是否可用。
func runMockToolsDemo() error {
	order, err := tool.QueryOrder("S0123")
	if err != nil {
		return err
	}

	fmt.Println("查询订单结果：")
	tool.PrintJSON(order)

	refundResult, err := tool.ApplyRefund(tool.RefundRequest{
		OrderID: "S0123",
		Amount:  399.00,
		Reason:  "商品质量问题",
	})
	if err != nil {
		return err
	}

	fmt.Println("\n退款受理结果：")
	tool.PrintJSON(refundResult)

	return nil
}

// runAgentLoopDemo 演示 Day 5 的 Agent 闭环：
// 1. 发送用户问题和工具定义；
// 2. 模型返回 tool_calls；
// 3. Go 解析并执行本地工具；
// 4. 把 assistant 的 tool_calls 消息和 role=tool 的结果消息追加到 messages；
// 5. 再次请求模型，直到模型不再调用工具或达到最大轮数。
func runAgentLoopDemo() error {
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}

	client := llm.NewClient(llm.Options{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
	})

	userContent := "帮我查询一下订单，订单号是S0123？另外我想知道，香辣鸡腿堡多少钱？"
	messages := []llm.Message{
		{
			Role:    "user",
			Content: &userContent,
		},
	}
	tools := tool.Definitions() // 返回提前写好的工具定义

	// 整个 Agent 闭环共享一个总超时，避免多轮模型请求或工具执行一直挂起。
	ctx, cancel := context.WithTimeout(context.Background(), agentTotalTimeout)
	defer cancel()

	// 进入 Agent 循环前先检索知识库。RAG 只负责补充规则和背景，
	// 后续模型仍可根据需要调用 queryOrder、applyRefund 等工具。
	//在进入loop循环之前，就查询rag
	ragMessage, ragResults, ragErr := buildAgentRAGContext(ctx, cfg, userContent)
	if ragErr != nil {
		fmt.Printf("RAG 检索未启用，降级为纯工具调用：%v\n", ragErr)
	} else {
		fmt.Println("========== RAG 知识检索 ==========")
		fmt.Printf("命中 %d 条知识片段：\n", len(ragResults))
		for i, result := range ragResults {
			fmt.Printf("[%d] 相似度：%.6f，来源：%s，章节：%s\n", i+1, result.Score, result.SourceFile, result.Section)
		}
		messages = append([]llm.Message{ragMessage}, messages...)
	}

	// toolRetries 按工具名记录连续失败次数。
	// 模型修正参数后会生成新的 tool_call_id 和 arguments，因此不能按原始参数指纹统计。
	toolRetries := make(map[string]int)

	// 每一轮都把完整对话历史和工具定义发给模型；最多执行 maxAgentRounds 轮，防止无限工具调用。
	for round := 1; round <= maxAgentRounds; round++ {
		//fmt.Printf("\n========== Agent 第 %d 轮请求 ==========\n", round)

		// 第一段：组装本轮请求。messages 包含用户问题、历史 assistant 消息和上一轮工具结果。
		req := llm.ChatRequest{
			Messages: messages,
			Tools:    tools,
		}

		// 第二段：打印请求体，方便学习和排查模型实际收到的上下文。

		// 第三段：调用 DeepSeek Chat Completions。
		resp, err := client.Chat(ctx, req)
		if err != nil {
			return err
		}

		// 第四段：打印模型原始返回，观察文本、推理内容和 tool_calls。
		fmt.Printf("\n========== Agent 第 %d 轮请求 ==========\n", round)
		tool.DD(req, resp)
		fmt.Printf("\n========== Agent 第 %d 轮请求 ==========\n", round)

		// 第五段：没有工具调用时，说明模型已经给出最终回答，Agent 闭环结束。
		if len(resp.ToolCalls) == 0 {
			answer := strings.TrimSpace(resp.Content)
			if answer == "" {
				answer = "（模型没有返回文本内容）"
			}

			// 提取引用的编号，
			citations := buildCitations(answer, ragResults)
			fmt.Println("\n=== 最终回答 ===")
			fmt.Println(answer)
			printCitations(citations)

			result := AgentResult{
				Answer:    answer,
				Citations: citations,
			}
			resultJSON, marshalErr := json.MarshalIndent(result, "", "  ")
			if marshalErr != nil {
				return fmt.Errorf("序列化最终结果失败: %w", marshalErr)
			}
			fmt.Println("\n=== 结构化结果 ===")
			fmt.Println(string(resultJSON))
			return nil
		}

		// 第六段：先把本轮 assistant 消息原样加入历史。
		// 这条消息必须保留 tool_calls，下一轮 tool 消息才能通过 tool_call_id 对应上。
		// 有 tool_calls 时 content 通常为 null，因此这里不要传空字符串。
		messages = append(messages, llm.Message{
			Role:      "assistant",
			ToolCalls: resp.ToolCalls,
			Reasoning: resp.Reasoning,
		})

		// 第七段：逐个执行模型返回的工具调用，并把结果追加为 role=tool 消息。
		for i, call := range resp.ToolCalls {
			fmt.Printf("\n--- 执行工具调用 %d ---\n", i+1)
			fmt.Printf("tool_call_id: %s\n", call.ID)
			fmt.Printf("tool_name: %s\n", call.Function.Name)
			fmt.Printf("arguments: %s\n", call.Function.Arguments)
			// 7.1 先解析并校验模型生成的 JSON 参数；解析失败时把错误作为工具结果回传。
			parsed, parseErr := tool.ParseToolCall(call.ID, call.Function.Name, call.Function.Arguments)
			// 注意：这一步是解析工具调用参数，并不是实际的工具调用
			if parseErr != nil {
				fmt.Println("解析/校验失败：", parseErr)
				// 在模型返回之后，执行工具调用，发现报错了，然后根据报错信息自动优化。
				retryKey := call.Function.Name
				if toolRetries[retryKey] >= maxToolRetries {
					errorContent, marshalErr := marshalToolErrorMessage(call.ID, call.Function.Name, fmt.Errorf("工具参数连续失败，已达到最大重试次数 %d；请停止重试并转人工或提示稍后再试：%w", maxToolRetries, parseErr))
					if marshalErr != nil {
						return marshalErr
					}
					messages = append(messages, llm.Message{
						Role:       "tool",
						Name:       call.Function.Name,
						ToolCallID: call.ID,
						Content:    &errorContent,
					})
					continue
				}

				toolRetries[retryKey]++
				fmt.Printf("Reflexion 重试记录：tool=%s attempt=%d error=%s\n", retryKey, toolRetries[retryKey], parseErr)
				errorContent, marshalErr := marshalToolErrorMessage(call.ID, call.Function.Name, parseErr)
				if marshalErr != nil {
					return marshalErr
				}
				messages = append(messages, llm.Message{
					Role:       "tool",
					Name:       call.Function.Name,
					ToolCallID: call.ID,
					Content:    &errorContent,
				})
				continue
			}

			// 7.2 参数合法后执行本地工具；ExecuteSafe 会把工具内部 panic 转成普通错误。
			executeResult, toolErr := tool.ExecuteSafe(parsed)
			// 这是实际的工具调用。
			if toolErr != nil {
				// 工具执行失败，也要将失败结果回传给模型，让模型决定是否修正参数或向用户说明。
				fmt.Println("工具执行失败：", toolErr)

				retryKey := parsed.ToolName
				if toolRetries[retryKey] >= maxToolRetries {
					errorContent, marshalErr := marshalToolErrorMessage(parsed.ToolCallID, parsed.ToolName, fmt.Errorf("工具连续执行失败，已达到最大重试次数 %d；请停止重试并转人工或提示稍后再试：%w", maxToolRetries, toolErr))

					if marshalErr != nil {
						return marshalErr
					}

					messages = append(messages, llm.Message{
						Role:       "tool",
						Name:       parsed.ToolName,
						ToolCallID: parsed.ToolCallID,
						Content:    &errorContent,
					})
					continue
				}
				toolRetries[retryKey]++
				fmt.Printf("Reflexion 重试记录：tool=%s attempt=%d error=%s\n", retryKey, toolRetries[retryKey], toolErr)
				errorContent, marshalErr := marshalToolErrorMessage(parsed.ToolCallID, parsed.ToolName, toolErr)
				if marshalErr != nil {
					return marshalErr
				}
				messages = append(messages, llm.Message{
					Role:       "tool",
					Name:       parsed.ToolName,
					ToolCallID: parsed.ToolCallID,
					Content:    &errorContent,
				})
				continue
			} else {
				// 成功后清除该工具的连续失败计数。
				delete(toolRetries, parsed.ToolName)
				// 7.3 执行成功后，把工具结果序列化为字符串并追加到 messages，供下一轮模型继续推理。
				fmt.Println("工具执行结果：")
				fmt.Println(executeResult.Content)

				toolContent := executeResult.Content
				messages = append(messages, llm.Message{
					Role:       "tool",
					Name:       executeResult.ToolName,
					ToolCallID: executeResult.ToolCallID,
					Content:    &toolContent,
				})
			}
		}
	}

	return fmt.Errorf("已达到最大 Agent 轮数 %d，仍未得到最终回答；请检查模型是否在反复调用同一工具，或工具结果是否缺少必要信息", maxAgentRounds)
}

// buildAgentRAGContext 检索与用户问题相关的知识库片段，并组装成 system 消息。
//
// RAG 只负责提供规则、流程和背景信息，不替代实时订单查询或退款工具。
// 检索失败时由调用方降级为纯工具调用，不阻断 Agent 循环。
func buildAgentRAGContext(ctx context.Context, cfg *config.Config, query string) (llm.Message, []config.SearchResult, error) {
	if cfg == nil {
		return llm.Message{}, nil, fmt.Errorf("配置为空")
	}
	if strings.TrimSpace(cfg.Embedding.APIKey) == "" ||
		strings.TrimSpace(cfg.Embedding.BaseURL) == "" ||
		strings.TrimSpace(cfg.Embedding.Model) == "" {
		return llm.Message{}, nil, fmt.Errorf("embedding 配置不完整")
	}

	embedder := llm.NewEmbeddingClient(llm.EmbeddingOptions{
		APIKey:    cfg.Embedding.APIKey,
		BaseURL:   cfg.Embedding.BaseURL,
		Model:     cfg.Embedding.Model,
		Dimension: cfg.Embedding.Dimension,
		BatchSize: cfg.Embedding.BatchSize,
		Timeout:   60 * time.Second,
	})

	retriever, err := config.NewRetriever(config.DefaultChunkOutPath, config.DefaultEmbeddingOutPath, embedder)
	if err != nil {
		return llm.Message{}, nil, err
	}

	results, err := retriever.Search(ctx, query, agentRAGTopK)
	if err != nil {
		return llm.Message{}, nil, err
	}
	if len(results) == 0 {
		return llm.Message{}, nil, fmt.Errorf("没有命中可用知识片段")
	}

	var builder strings.Builder
	builder.WriteString("你是肯德基门店客服助手。以下是从本地知识库检索到的参考内容。\n")
	builder.WriteString("使用规则：\n")
	builder.WriteString("1. 知识库只提供规则、流程和背景信息，不能替代订单查询、退款申请等工具结果。\n")
	builder.WriteString("2. 涉及订单状态、退款金额、退款单号等实时业务数据时，必须以工具返回结果为准。\n")
	builder.WriteString("3. 如果知识库与工具结果冲突，不要自行编造；应说明冲突点，并优先使用工具返回的实时数据。\n")
	builder.WriteString("4. 不要输出 chunk_id、向量相似度或原始 JSON，除非用户明确要求调试信息。\n")
	builder.WriteString("5. 回答中使用知识库事实时，必须在对应事实句末尾标注编号，例如 [1]、[2]。\n")
	builder.WriteString("6. 只能使用当前提供的编号；不要编造不存在的引用编号。\n")
	builder.WriteString("7. 如果知识库没有足够信息，直接说明无法确认，不要猜测。\n\n")
	builder.WriteString("知识库片段：\n")

	for i, result := range results {
		builder.WriteString(fmt.Sprintf("\n[%d]\n", i+1))
		if result.SourceTitle != "" {
			builder.WriteString(fmt.Sprintf("标题：%s\n", result.SourceTitle))
		}
		if result.Section != "" {
			builder.WriteString(fmt.Sprintf("章节：%s\n", result.Section))
		}
		if result.StoreID != "" {
			builder.WriteString(fmt.Sprintf("门店：%s\n", result.StoreID))
		}
		builder.WriteString(fmt.Sprintf("来源：%s\n", result.SourceFile))
		builder.WriteString("正文：\n")
		builder.WriteString(truncateRAGText(result.Content, agentRAGMaxChars))
	}

	content := builder.String()
	return llm.Message{
		Role:    "system",
		Content: &content,
	}, results, nil
}

// truncateRAGText 按 rune 截断知识片段，避免按字节截断导致中文乱码。
func truncateRAGText(text string, maxRunes int) string {
	text = strings.TrimSpace(text)
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes]) + "\n……（内容过长，已截断）"
}

// buildCitations 从最终回答中提取引用编号，并映射回本次检索结果。
//
// 当前阶段只过滤不存在的编号并去重，不校验引用内容是否与原文一致。
// 没有检索结果时返回空切片，避免把模型幻觉出的编号当成有效来源。
func buildCitations(answer string, results []config.SearchResult) []Citation {
	if len(results) == 0 || strings.TrimSpace(answer) == "" {
		return []Citation{}
	}

	// 这里设定引用时 [1] [2] [3] 这样的格式
	matches := citationPattern.FindAllStringSubmatch(answer, -1)
	seen := make(map[int]struct{}, len(matches))
	citations := make([]Citation, 0, len(matches))

	for _, match := range matches {
		index, err := strconv.Atoi(match[1])
		if err != nil || index < 1 || index > len(results) {
			continue
		}
		if _, exists := seen[index]; exists {
			continue
		}
		seen[index] = struct{}{}

		result := results[index-1]
		citations = append(citations, Citation{
			Index:       index,
			ChunkID:     result.ChunkID,
			SourceFile:  result.SourceFile,
			SourceTitle: result.SourceTitle,
			Section:     result.Section,
			Score:       result.Score,
		})
	}

	sort.SliceStable(citations, func(i, j int) bool {
		return citations[i].Index < citations[j].Index
	})
	return citations
}

// printCitations 在终端展示模型实际引用的文档和章节。
func printCitations(citations []Citation) {
	if len(citations) == 0 {
		fmt.Println("\n=== 参考来源 ===")
		fmt.Println("（模型未返回有效引用编号）")
		return
	}

	fmt.Println("\n=== 参考来源 ===")
	for _, citation := range citations {
		section := citation.Section
		if section == "" {
			section = "未提供章节"
		}
		fmt.Printf("[%d] %s｜%s\n", citation.Index, citation.SourceFile, section)
	}
}

// marshalToolErrorMessage 把解析或执行错误包装成模型可读的 tool 消息内容。
//
// 返回的 JSON 会作为 role=tool 消息的 content 回传，让模型知道是哪个工具、因为什么失败，
// 并决定是否修正参数重试或直接向用户说明。
func marshalToolErrorMessage(toolCallID, toolName string, err error) (string, error) {
	payload := struct {
		OK      bool   `json:"ok"`
		Tool    string `json:"tool"`
		Message string `json:"message"`
	}{
		OK:      false,
		Tool:    toolName,
		Message: err.Error(),
	}

	bytes, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return "", fmt.Errorf("序列化工具错误结果失败：%w", marshalErr)
	}
	return string(bytes), nil
}

// runToolSchemaDemo 发送一条售后请求，并携带两个工具定义。
// 拿到 tool_calls 后，在同一个循环里解析 arguments、校验参数；今天不执行本地工具。
// 该函数用于观察模型如何按照 Schema 生成工具调用参数。
func runToolSchemaDemo() error {
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}

	client := llm.NewClient(llm.Options{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
	})

	day3Content := "我想查询订单信息，订单号是 S0123，退款金额是 5 元，退款原因是商品有瑕疵。"
	msg := llm.ChatRequest{
		Messages: []llm.Message{
			{
				Role:    "user",
				Content: &day3Content,
			},
		},
		Tools: tool.Definitions(),
	}
	resp, err := client.Chat(context.Background(), msg)
	tool.DD("请求体：", msg)
	tool.DD("大模型返回：", resp)
	if err != nil {
		return err
	}

	fmt.Println("=== finish_reason ===")
	fmt.Println(resp.FinishReason)

	fmt.Println("\n=== 模型最终文本 ===")
	if resp.Content == "" {
		fmt.Println("（无最终文本，可能返回了工具调用）")
	} else {
		fmt.Println(resp.Content)
	}

	fmt.Println("\n=== 模型工具调用 ===")
	if len(resp.ToolCalls) == 0 {
		fmt.Println("（没有返回 tool_calls）")
		return nil
	}

	for i, call := range resp.ToolCalls {
		fmt.Printf("\n工具调用 %d:\n", i+1)
		fmt.Printf("  tool_call_id: %s\n", call.ID)
		fmt.Printf("  tool_name: %s\n", call.Function.Name)
		fmt.Printf("  原始 arguments: %s\n", call.Function.Arguments)

		parsed, parseErr := tool.ParseToolCall(call.ID, call.Function.Name, call.Function.Arguments)
		if parseErr != nil {
			fmt.Println("  解析/校验失败：", parseErr)
			continue
		}

		fmt.Println("  解析结果：")
		tool.PrintJSON(parsed)

		switch parsed.ToolName {
		case "queryOrder":
			fmt.Printf("  校验通过：准备查询订单 %s\n", parsed.QueryOrder.OrderID)
		case "applyRefund":
			fmt.Printf("  校验通过：准备退款，订单号=%s，金额=%.2f，原因=%s\n",
				parsed.ApplyRefund.OrderID,
				parsed.ApplyRefund.Amount,
				parsed.ApplyRefund.Reason,
			)
		}
	}

	return nil
}
