// Package main 是程序入口。
// 当前阶段：默认进入 Agent 循环，先注入 RAG 知识上下文，再由模型决定是否调用工具。
// 需要复盘旧阶段时，可在 main 中切换入口。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"ai-agent/internal/agent"
	"ai-agent/internal/config"
	"ai-agent/internal/db"
	"ai-agent/internal/llm"
	"ai-agent/internal/rag"
	"ai-agent/internal/service"
	"ai-agent/internal/session"
	"ai-agent/internal/tool"
	"ai-agent/internal/tool/tools"
	"ai-agent/internal/utils"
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
	// -user/--user 是交互模式的启动参数，不是子命令；先放行到下面的交互逻辑，
	// 否则会被当成未知命令直接退出。
	isUserFlag := len(os.Args) > 1 && (os.Args[1] == "-user" || os.Args[1] == "--user")

	// 有子命令时进入第二周 RAG 工具入口；没有参数时保留第一周 Agent 闭环演示。
	// 这样可以在同一个 cmd/agent 入口中同时兼容学习阶段演示和知识库切块命令。
	if len(os.Args) > 1 && !isUserFlag {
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

	// 默认进入常驻命令行交互：程序启动后持续等待用户输入，
	// 模型返回 stop 只代表当前一轮结束，不退出整个程序。
	if err := runInteractiveAgent(); err != nil {
		fmt.Println("交互式 Agent 启动失败：", err)
	}
}

// printUsage 输出命令行帮助。
// 这里只列出当前已经实现的命令，避免把尚未实现的 Embedding/RAG 命令写成可用功能。
func printUsage() {
	fmt.Println("用法：")
	fmt.Println("  go run ./cmd/agent -user 小明       以指定用户名启动 Agent 闭环（必填，会读取该用户的历史会话）")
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
	opts := rag.ChunkOptions{
		KnowledgeDir: rag.DefaultKnowledgeDir,
		OutputPath:   rag.DefaultChunkOutPath,
		ChunkSize:    rag.DefaultChunkSize,
		Overlap:      rag.DefaultChunkOverlap,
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
	summary, err := rag.BuildChunks(opts)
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
	chunkPath := rag.DefaultChunkOutPath
	outputPath := rag.DefaultEmbeddingOutPath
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
	chunkFile, err := rag.LoadChunks(chunkPath)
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
	records, err := rag.BuildEmbeddingRecords(
		chunkFile.Chunks,
		vectors,
		cfg.Embedding.Model,
		cfg.Embedding.Dimension,
	)
	if err != nil {
		return err
	}
	if err := rag.WriteEmbeddingFile(outputPath, cfg.Embedding.Model, cfg.Embedding.Dimension, records); err != nil {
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
	path := rag.DefaultChunkOutPath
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
	file, err := rag.LoadChunks(path)
	if err != nil {
		return err
	}

	// 第四段：先按门店过滤，再统计过滤后的 chunk，方便检查门店隔离是否生效。
	chunks := rag.FilterChunksByStore(file.Chunks, storeID)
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
	chunkPath := rag.DefaultChunkOutPath
	embeddingPath := rag.DefaultEmbeddingOutPath
	configPath := config.DefaultPath
	topK := rag.DefaultTopK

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
	retriever, err := rag.NewRetriever(chunkPath, embeddingPath, embedder)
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
// 当前 main 的无参数入口默认运行常驻交互函数 runInteractiveAgent；本函数主要用于单独学习和对照。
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
	orderSvc := service.NewOrderService()
	order, err := orderSvc.GetByID("S0123")
	if err != nil {
		return err
	}

	fmt.Println("查询订单结果：")
	utils.PrintJSON(order)

	refundSvc := service.NewRefundService(db.NewDefaultRefundRepository(), orderSvc)
	app, err := refundSvc.CreateApplication(service.RefundRequest{
		OrderID: "S0123",
		Amount:  399.00,
		Reason:  "商品质量问题",
	})
	if err != nil {
		return err
	}

	refundResult, err := refundSvc.ConfirmAndExecute(app.ApplicationID)
	if err != nil {
		return err
	}

	fmt.Println("\n退款受理结果：")
	utils.PrintJSON(refundResult)

	return nil
}

// resolveUserID 解析本次启动使用的用户名。
//
// 用户名必须显式指定：会话历史按用户名存放，没有用户名就不知道读谁的记录，
// 系统无法服务，因此这里直接返回错误，而不是退回某个默认用户。
// 当前阶段不做身份核对：用户名只用于区分历史文件里的不同人，程序直接采信。
func resolveUserID() (string, error) {
	for i := 1; i < len(os.Args); i++ {
		if os.Args[i] != "-user" && os.Args[i] != "--user" {
			continue
		}
		if i+1 >= len(os.Args) {
			return "", fmt.Errorf("-user 后面需要填写用户名，例如：go run ./cmd/agent -user 小明")
		}
		return session.NormalizeUserID(os.Args[i+1])
	}

	return "", fmt.Errorf("必须指定用户名，否则无法确定读取谁的会话历史；请使用 -user 参数启动，例如：go run ./cmd/agent -user 小明")
}

// saveSession 在每轮对话结束后把历史落盘。
//
// 写失败只提示、不中断对话：历史没存上不该影响这一轮已经给出的回答，
// 用户下一句话仍然可以继续问。
func saveSession(store *session.Store, sess *session.Session) {
	if err := store.Save(sess); err != nil {
		fmt.Println("保存会话历史失败：", err)
	}
}

// runInteractiveAgent 启动常驻命令行交互。
//
// 外层循环负责持续读取用户输入；每处理完一条消息，模型返回 stop 后只结束当前轮，
// 不退出程序。只有用户输入 exit/quit 或输入流结束时才退出。
func runInteractiveAgent() error {
	// 加载配置并创建模型客户端。
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}
	client := llm.NewClient(llm.Options{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
	})

	// 业务服务：订单查询与退款流程，退款申请落本地 JSON 文件。
	orderSvc := service.NewOrderService()
	refundSvc := service.NewRefundService(db.NewDefaultRefundRepository(), orderSvc)

	// 工具注册表：所有可被模型调用的工具都在 tools 包里统一装配。
	// 知识库检索器在启动时只构造一次；构造失败表示知识库未启用，不阻断其余工具。
	retriever, retrieverErr := buildKnowledgeRetriever(cfg)
	if retrieverErr != nil {
		fmt.Println("知识库未启用（订单与退款工具不受影响）：", retrieverErr)
	}
	registry, err := tools.NewDefaultRegistry(orderSvc, refundSvc, retriever)
	if err != nil {
		return err
	}

	// 结构化按钮动作处理器，负责确认/取消退款。
	actionHandler := agent.NewActionHandler(refundSvc)

	// 会话历史按用户名落盘，重启后可以接着上一段对话继续聊。
	// 当前阶段不做身份核对：用户名由用户自报，程序直接采信。
	store, storeErr := session.NewStore(session.DefaultStorePath)
	if storeErr != nil {
		return storeErr
	}
	userID, userErr := resolveUserID()
	if userErr != nil {
		return userErr
	}
	sess := store.Get(userID)
	fmt.Printf("当前用户：%s｜已恢复 %d 条历史消息\n", sess.UserID, sess.Len())

	toolDefs := registry.Definitions() // 工具定义

	// 命令行输入扫描器。Windows 终端输入中文时使用默认编码，bufio 按行读取即可。
	scanner := bufio.NewScanner(os.Stdin) // 创建一个**标准输入读取器**
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	fmt.Println("========== 售后 Agent 命令行模式 ==========")
	fmt.Println("直接输入问题即可。")
	fmt.Println("确认退款：/confirm <application_id>")
	fmt.Println("取消退款：/cancel <application_id>")
	fmt.Println("退出程序：exit 或 quit")
	fmt.Println("==========================================")

	// 外层常驻循环：等待下一条用户输入。
	for {
		fmt.Print("\n用户：")
		if !scanner.Scan() { // 读取内容
			// 输入流结束，例如 Ctrl+Z 或终端关闭，正常退出。
			fmt.Println("\n输入已结束，程序退出。")
			return nil
		}

		// 去除首尾空白；空输入不请求模型。
		rawInput := strings.TrimSpace(scanner.Text())
		if rawInput == "" {
			continue
		}

		// 退出命令只结束外层交互，不影响历史和退款数据。
		if rawInput == "exit" || rawInput == "quit" || rawInput == "/exit" || rawInput == "/quit" {
			fmt.Println("再见。")
			return nil
		}

		// 每一轮使用独立超时，避免某一条请求长期挂起后整个 CLI 卡死。
		ctx, cancel := context.WithTimeout(context.Background(), agentTotalTimeout)

		// 先判断是否为结构化动作命令。 /xx 开头的回复，识别为结构化动作，
		// /confirm 和 /cancel 模拟前端按钮，不经过模型意图识别和关键词判断。
		actionInput, isAction, actionErr := parseCLIPlayerAction(rawInput)
		if actionErr != nil {
			fmt.Println("动作命令格式错误：", actionErr)
			cancel()
			continue
		}

		if isAction {
			// 结构化动作直接进入程序校验和工具执行链路。
			// 程序根据用户的结构化输入，执行动作，并将结果传给模型，然后让模型给出返回
			turnErr := runActionTurn(ctx, client, sess, toolDefs, actionHandler, actionInput)
			cancel()
			if turnErr != nil {
				fmt.Println("动作处理失败：", turnErr)
			}
			saveSession(store, sess)
			continue
		}

		// 普通文本进入模型链路。知识库检索已改为工具，由模型在需要时自行调用。
		turnErr := runTextTurn(ctx, client, sess, toolDefs, registry, rawInput)
		cancel()
		if turnErr != nil {
			fmt.Println("本轮处理失败：", turnErr)
		}
		saveSession(store, sess)
	}
}

// parseCLIPlayerAction 解析命令行模拟的按钮动作。
//
// 支持格式：
//
//	/confirm RA-XXXX
//	/cancel RA-XXXX
//
// 它只负责把命令转换成 agent.UserInput；申请 ID 是否存在、是否过期、是否已执行，
// 仍由退款服务和动作处理器校验。
func parseCLIPlayerAction(raw string) (agent.UserInput, bool, error) {
	// 非斜杠命令都按普通文本处理。
	if !strings.HasPrefix(raw, "/") {
		return agent.UserInput{}, false, nil
	}

	// 按空白拆分命令和申请 ID。
	parts := strings.Fields(raw)
	if len(parts) == 0 {
		return agent.UserInput{}, false, nil
	}

	command := strings.ToLower(parts[0])
	switch command {
	case "/confirm", "/cancel":
		// 按钮动作必须携带申请 ID，不能根据当前对话猜测。
		if len(parts) < 2 || strings.TrimSpace(parts[1]) == "" {
			return agent.UserInput{}, true, fmt.Errorf("%s 后需要填写 application_id，例如：%s RA-123456", command, command)
		}

		action := agent.ActionConfirmRefund
		if command == "/cancel" {
			action = agent.ActionCancelRefund
		}
		return agent.NewActionInput(action, parts[1], nil), true, nil

	default:
		// 未知斜杠命令不直接报错退出，交给模型判断是否为用户输入。
		return agent.UserInput{}, false, nil
	}
}

// runTextTurn 处理一条普通文本消息。
//
// 它会追加用户消息、循环调用模型和工具，直到模型给出最终回答。
// 知识库不再预先检索：模型需要时自己调用 searchKnowledgeBase，
// 检索结果作为 tool 消息进入历史，后续轮次都能看到查过什么。
func runTextTurn(
	ctx context.Context,
	client *llm.Client,
	sess *session.Session,
	toolDefs []tool.Definition,
	registry *tool.Registry,
	userContent string,
) error {
	// 普通文本先追加到历史，模型才能看到完整上下文。
	sess.Append(llm.Message{
		Role:    "user",
		Content: &userContent,
	})

	// toolRetries 按工具名记录连续失败次数。
	// 模型修正参数后会生成新的 tool_call_id 和 arguments，因此不能按原始参数指纹统计。
	toolRetries := make(map[string]int)

	// 每轮固定的系统提示，不携带任何检索内容。
	systemMessage := buildAgentSystemMessage()

	// 最多执行 maxAgentRounds 轮模型请求，防止模型持续调用工具造成死循环。
	for round := 1; round <= maxAgentRounds; round++ {
		// 组装当前请求。历史按上限裁剪后再送出，避免上下文无限增长。
		requestMessages := append(
			[]llm.Message{systemMessage},
			sess.MessagesForModel(session.DefaultMaxMessages)...,
		)
		req := llm.ChatRequest{
			Messages: requestMessages,
			Tools:    toolDefs,
		}
		// 调用模型。
		resp, err := client.Chat(ctx, req)
		if err != nil {
			return err
		}
		fmt.Printf("\n========== Agent 第 %d 轮请求开始 ==========\n", round)
		utils.DD(req, resp)
		fmt.Printf("\n========== Agent 第 %d 轮请求结束 ==========\n", round)
		// 没有工具调用时，模型已经给出当前轮最终回答。
		// 这里只结束当前轮，不退出外层 CLI。
		if len(resp.ToolCalls) == 0 {
			return handleFinalAnswer(sess, resp.Content)
		}
		// 有工具调用时，执行工具并把结果写回历史。
		if err := executeModelToolCalls(ctx, sess, resp, registry, toolRetries); err != nil {
			return err
		}
	}
	return fmt.Errorf("已达到最大 Agent 轮数 %d，仍未得到最终回答；请检查模型是否在反复调用同一工具，或工具结果是否缺少必要信息", maxAgentRounds)
}

// handleFinalAnswer 处理模型返回的最终文本回答。
// 它负责清洗回答、写入历史、生成引用、打印结果并输出结构化 JSON。
func handleFinalAnswer(
	sess *session.Session,
	content string,
) error {
	answer := strings.TrimSpace(content)
	if answer == "" {
		answer = "（模型没有返回文本内容）"
	}

	// 把最终回答追加到历史，供下一轮对话使用。
	sess.Append(llm.Message{
		Role:    "assistant",
		Content: &answer,
	})

	// 引用来源从整个会话历史里回填，而不是只看本轮检索：
	// 模型复用了历史中的检索结果时，来源依然能对上。
	citations := buildCitations(answer, buildCitationIndex(sess))
	fmt.Println("\n=== 最终回答 ===")
	fmt.Println(answer)
	printCitations(citations)

	// 输出结构化结果，方便后续 HTTP 接口或前端直接消费。
	result := AgentResult{Answer: answer, Citations: citations}
	resultJSON, marshalErr := json.MarshalIndent(result, "", "  ")
	if marshalErr != nil {
		return fmt.Errorf("序列化最终结果失败: %w", marshalErr)
	}
	fmt.Println("\n=== 结构化结果 ===")
	fmt.Println(string(resultJSON))
	return nil
}

// executeModelToolCalls 执行模型本轮返回的全部工具调用。
// 它负责写入 assistant.tool_calls，并为每个调用追加成功或失败的 tool 消息。
func executeModelToolCalls(
	ctx context.Context,
	sess *session.Session,
	resp *llm.ChatResponse,
	registry *tool.Registry,
	toolRetries map[string]int,
) error {
	// 先把 assistant 的 tool_calls 消息加入历史。
	// 后续 tool 消息必须通过 tool_call_id 与它配对。
	sess.Append(llm.Message{
		Role:      "assistant",
		ToolCalls: resp.ToolCalls,
		Reasoning: resp.Reasoning,
	})

	// 逐个执行模型返回的工具调用。
	for i, call := range resp.ToolCalls {
		fmt.Printf("\n--- 执行工具调用 %d ---\n", i+1)
		fmt.Printf("tool_call_id: %s\n", call.ID)
		fmt.Printf("tool_name: %s\n", call.Function.Name)
		fmt.Printf("arguments: %s\n", call.Function.Arguments)

		// 注册表统一负责查找工具、执行和序列化结果，并把 panic 转成错误。
		executeResult, toolErr := registry.Execute(ctx, tool.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: json.RawMessage(call.Function.Arguments),
		})
		if toolErr != nil {
			fmt.Println("工具执行失败：", toolErr)
			if err := appendToolErrorOrRetry(ctx, sess, toolRetries, call.ID, call.Function.Name, toolErr); err != nil {
				return err
			}
			continue
		}

		// 成功后清除该工具的连续失败计数。
		delete(toolRetries, call.Function.Name)
		fmt.Println("工具执行结果：")
		fmt.Println(executeResult.Content)

		// 把工具结果追加到历史，下一轮模型可以继续推理。
		// 知识库检索结果也在这里落进历史，最终回答的引用就靠它回填。
		toolContent := executeResult.Content
		sess.Append(llm.Message{
			Role:       "tool",
			Name:       executeResult.ToolName,
			ToolCallID: executeResult.ToolCallID,
			Content:    &toolContent,
		})
	}

	return nil
}

// runActionTurn 处理按钮、卡片或命令行模拟的结构化动作。
//
// 动作不经过模型意图识别，直接由程序校验申请 ID、状态、有效期和幂等。
// 工具执行完成后，再把 assistant/tool 消息追加到历史，并请求模型生成用户可读说明。
func runActionTurn(
	ctx context.Context,
	client *llm.Client,
	sess *session.Session,
	toolDefs []tool.Definition,
	handler *agent.ActionHandler,
	input agent.UserInput,
) error {
	// 结构化动作先由程序校验和执行，不经过模型意图识别。
	actionResult, err := handler.Handle(ctx, input)
	if err != nil {
		// 协议校验失败时没有真实工具调用，不能伪造 tool 消息，只提示用户修正。
		fmt.Println("动作校验失败：", err)
		return nil
	}

	// 把这次程序触发的动作补成一条标准工具调用消息，便于模型理解上下文。
	toolName := "confirmRefund"
	if input.Action == agent.ActionCancelRefund {
		toolName = "cancelRefund"
	}
	callID := fmt.Sprintf("action-%s-%d", toolName, time.Now().UnixNano())
	argumentsJSON, err := json.Marshal(map[string]string{"application_id": input.ApplicationID})
	if err != nil {
		return fmt.Errorf("序列化动作参数失败：%w", err)
	}

	sess.Append(llm.Message{
		Role: "assistant",
		ToolCalls: []llm.ToolCall{{
			ID:   callID,
			Type: "function",
			Function: llm.ToolCallFunction{
				Name:      toolName,
				Arguments: string(argumentsJSON),
			},
		}},
	})

	// 把动作执行结果作为工具结果写回历史。
	resultJSON, err := json.Marshal(actionResult)
	if err != nil {
		return fmt.Errorf("序列化动作结果失败：%w", err)
	}
	toolContent := string(resultJSON)
	sess.Append(llm.Message{
		Role:       "tool",
		Name:       toolName,
		ToolCallID: callID,
		Content:    &toolContent,
	})

	// 动作完成后请求模型，让模型根据真实工具结果生成最终说明。
	req := llm.ChatRequest{
		Messages: sess.MessagesForModel(session.DefaultMaxMessages),
		Tools:    toolDefs,
	}
	resp, err := client.Chat(ctx, req)
	if err != nil {
		return err
	}

	answer := strings.TrimSpace(resp.Content)
	if answer == "" {
		answer = "动作已处理，但模型没有返回说明。"
	}
	sess.Append(llm.Message{
		Role:    "assistant",
		Content: &answer,
	})

	fmt.Println("\n=== 动作处理结果 ===")
	fmt.Println(answer)
	return nil
}

// appendToolErrorOrRetry 把工具解析或执行错误追加到消息历史。
//
// 未达到重试上限时，模型可以根据错误修正参数；达到上限时，错误消息会明确要求停止重试。
func appendToolErrorOrRetry(
	ctx context.Context,
	sess *session.Session,
	toolRetries map[string]int,
	toolCallID string,
	toolName string,
	err error,
) error {
	// 上下文取消时不再继续生成错误消息。
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// 达到最大重试次数后，把停止重试要求写入工具结果。
	if toolRetries[toolName] >= maxToolRetries {
		errorContent, marshalErr := tool.MarshalErrorMessage(toolName, fmt.Errorf("工具连续失败，已达到最大重试次数 %d；请停止重试并转人工或提示稍后再试：%w", maxToolRetries, err))
		if marshalErr != nil {
			return marshalErr
		}
		sess.Append(llm.Message{
			Role:       "tool",
			Name:       toolName,
			ToolCallID: toolCallID,
			Content:    &errorContent,
		})
		return nil
	}

	// 未达到上限时累计失败次数，并把原始错误回传给模型。
	toolRetries[toolName]++
	fmt.Printf("Reflexion 重试记录：tool=%s attempt=%d error=%s\n", toolName, toolRetries[toolName], err)

	errorContent, marshalErr := tool.MarshalErrorMessage(toolName, err)
	if marshalErr != nil {
		return marshalErr
	}
	sess.Append(llm.Message{
		Role:       "tool",
		Name:       toolName,
		ToolCallID: toolCallID,
		Content:    &errorContent,
	})
	return nil
}

// buildKnowledgeRetriever 构造知识库检索器，启动时调用一次。
//
// 返回错误表示知识库不可用（Embedding 未配置或本地缓存缺失），
// 由调用方决定是否跳过知识工具，不影响订单与退款工具。
func buildKnowledgeRetriever(cfg *config.Config) (*rag.Retriever, error) {
	if cfg == nil {
		return nil, fmt.Errorf("配置为空")
	}
	if strings.TrimSpace(cfg.Embedding.APIKey) == "" ||
		strings.TrimSpace(cfg.Embedding.BaseURL) == "" ||
		strings.TrimSpace(cfg.Embedding.Model) == "" {
		return nil, fmt.Errorf("embedding 配置不完整")
	}

	embedder := llm.NewEmbeddingClient(llm.EmbeddingOptions{
		APIKey:    cfg.Embedding.APIKey,
		BaseURL:   cfg.Embedding.BaseURL,
		Model:     cfg.Embedding.Model,
		Dimension: cfg.Embedding.Dimension,
		BatchSize: cfg.Embedding.BatchSize,
		Timeout:   60 * time.Second,
	})
	return rag.NewRetriever(rag.DefaultChunkOutPath, rag.DefaultEmbeddingOutPath, embedder)
}

// buildAgentSystemMessage 组装每轮固定的系统提示。
//
// 知识库检索改为工具之后，这里只交代角色、能力边界和引用规则，
// 不再预先塞入任何检索内容；模型需要时自己调用工具。
func buildAgentSystemMessage() llm.Message {
	var builder strings.Builder
	builder.WriteString("你是肯德基门店客服助手，负责解答售后政策与办理业务流程。\n")
	builder.WriteString("可用能力：\n")
	builder.WriteString("1. searchKnowledgeBase：企业知识库，提供政策、时效、金额规则、办理流程等稳定事实。凡涉及这类事实，必须先调用该工具检索，不得凭印象作答；本次对话已查过且话题未变的，不要重复检索。\n")
	builder.WriteString("2. 订单与退款工具：订单状态、金额、退款单号等实时业务数据，一律以工具返回为准。\n")
	builder.WriteString("使用规则：\n")
	builder.WriteString("1. 知识库只提供规则、流程和背景信息，不能替代订单查询、退款申请等工具结果。\n")
	builder.WriteString("2. 如果知识库与工具结果冲突，不要自行编造；应说明冲突点，并优先使用工具返回的实时数据。\n")
	builder.WriteString("3. 不要输出 chunk_id、向量相似度或原始 JSON，除非用户明确要求调试信息。\n")
	builder.WriteString("4. 回答中引用知识库事实时，必须照抄该片段正文开头的编号，例如片段正文以 [47] 开头就写 [47]。这个编号是片段在知识库里的固定 ID，不是从 1 开始的顺序号，禁止按结果顺序自己重新编号。\n")
	builder.WriteString("5. 只能使用检索结果里真实出现过的编号；不要编造不存在的引用编号。\n")
	builder.WriteString("6. 如果知识库没有足够信息，直接说明无法确认，不要猜测。\n")
	content := builder.String()
	return llm.Message{
		Role:    "system",
		Content: &content,
	}
}

// buildCitationIndex 从会话历史里汇总知识库检索结果，建立"编号 → 来源"的映射。
//
// 编号是片段在知识库里的固定数字 ID，跟会话无关：同一条片段永远是同一个号，
// 不同批次的检索不会撞号，模型跨轮复用旧结论时引用的号依然能对上来源。
// 仍然按出现顺序覆盖，只为兜住历史里可能出现的异常数据，正常情况不会触发。
func buildCitationIndex(sess *session.Session) map[int]Citation {
	index := make(map[int]Citation)
	if sess == nil {
		return index
	}

	for _, msg := range sess.Messages {
		// 只关心知识库工具的返回；其他工具结果和对话消息都不参与引用。
		if msg.Role != "tool" || msg.Name != tools.KnowledgeToolName {
			continue
		}
		content := msg.MessageContent()
		if strings.TrimSpace(content) == "" {
			continue
		}

		// 工具结果本身就是序列化后的片段数组，直接解析即可。
		var chunks []tools.KnowledgeChunk
		if err := json.Unmarshal([]byte(content), &chunks); err != nil {
			continue
		}
		for _, chunk := range chunks {
			index[chunk.ID] = Citation{
				Index:       chunk.ID,
				ChunkID:     chunk.ChunkID,
				SourceFile:  chunk.SourceFile,
				SourceTitle: chunk.SourceTitle,
				Section:     chunk.Section,
				Score:       chunk.Score,
			}
		}
	}
	return index
}

// buildCitations 从最终回答中提取引用编号，并按索引映射回来源。
//
// 当前阶段只过滤不存在的编号并去重，不校验引用内容是否与原文一致。
// 索引里查不到的编号直接丢弃，避免把模型幻觉出的编号当成有效来源。
func buildCitations(answer string, index map[int]Citation) []Citation {
	// 最终回答为空时不生成引用。
	if strings.TrimSpace(answer) == "" {
		return []Citation{}
	}

	// 这里设定引用时 [1] [2] [3] 这样的格式。
	matches := citationPattern.FindAllStringSubmatch(answer, -1)

	// seen 用于去重，避免同一个编号在回答中出现多次时生成重复来源。
	seen := make(map[int]struct{}, len(matches))
	citations := make([]Citation, 0, len(matches))

	for _, match := range matches {
		// 把正则捕获到的编号转换成整数。
		number, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		// 历史里没有这个编号，说明是模型编的，直接忽略。
		citation, ok := index[number]
		if !ok {
			continue
		}
		if _, exists := seen[number]; exists {
			continue
		}
		seen[number] = struct{}{}
		citations = append(citations, citation)
	}

	// 按引用编号稳定排序，保证终端和结构化结果展示顺序一致。
	sort.SliceStable(citations, func(i, j int) bool {
		return citations[i].Index < citations[j].Index
	})
	return citations
}

// printCitations 在终端展示模型实际引用的文档和章节。
func printCitations(citations []Citation) {
	// 没有有效引用时明确提示，避免用户误以为回答有来源支撑。
	if len(citations) == 0 {
		fmt.Println("\n=== 参考来源 ===")
		fmt.Println("（模型未返回有效引用编号）")
		return
	}

	// 逐条打印编号、来源文件和章节；章节缺失时使用兜底文案。
	fmt.Println("\n=== 参考来源 ===")
	for _, citation := range citations {
		section := citation.Section
		if section == "" {
			section = "未提供章节"
		}
		fmt.Printf("[%d] %s｜%s\n", citation.Index, citation.SourceFile, section)
	}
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

	orderSvc := service.NewOrderService()
	refundSvc := service.NewRefundService(db.NewDefaultRefundRepository(), orderSvc)
	registry, err := tools.NewDefaultRegistry(orderSvc, refundSvc, nil)
	if err != nil {
		return err
	}

	msg := llm.ChatRequest{
		Messages: []llm.Message{
			{
				Role:    "user",
				Content: &day3Content,
			},
		},
		Tools: registry.Definitions(),
	}
	resp, err := client.Chat(context.Background(), msg)
	utils.DD("请求体：", msg)
	utils.DD("大模型返回：", resp)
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

		// 只校验工具是否已注册，不在这里执行，避免演示阶段产生真实退款。
		registered, ok := registry.Get(call.Function.Name)
		if !ok {
			fmt.Printf("  未知工具：%s\n", call.Function.Name)
			continue
		}
		fmt.Printf("  已注册工具：%s\n", registered.Name())
	}

	return nil
}
