// Package main 是程序入口。
// 当前阶段：默认进入 Agent 循环，先注入 RAG 知识上下文，再由模型决定是否调用工具。
// 需要复盘旧阶段时，可在 main 中切换入口。
//
// 这个入口同时承载两种角色：
//   - 命令行交互（runInteractiveAgent）：直接用终端聊天；
//   - 一次性子命令（chunk、embed、check、search）：维护知识库缓存。
package main

import (
	// bufio 按行读取标准输入。
	"bufio"
	// context 给每一轮对话一个超时上限。
	"context"
	// encoding/json 序列化动作参数和结果。
	"encoding/json"
	// fmt 命令行输出与错误构造。
	"fmt"
	// os 读取命令行参数和标准输入。
	"os"
	// strconv 把字符串形式的数字参数转成 int。
	"strconv"
	// strings 处理用户输入和结果展示。
	"strings"
	// time 超时时长和生成工具调用 ID。
	"time"

	// agent 提供结构化动作处理器和输入结构。
	"ai-agent/internal/agent"
	// chat 提供对话服务，命令行和 HTTP 接口共用它。
	"ai-agent/internal/chat"
	// config 读取配置。
	"ai-agent/internal/config"
	// db 提供退款数据仓储。
	"ai-agent/internal/db"
	// llm 提供大模型客户端和消息结构。
	"ai-agent/internal/llm"
	// rag 提供切块、向量缓存和检索。
	"ai-agent/internal/rag"
	// service 提供订单和退款业务。
	"ai-agent/internal/service"
	// session 提供会话历史存取。
	"ai-agent/internal/session"
	// tool 提供工具定义结构。
	"ai-agent/internal/tool"
	// tools 提供默认工具集装配。
	"ai-agent/internal/tool/tools"
	// utils 提供调试打印。
	"ai-agent/internal/utils"
)

const (
	// agentTotalTimeout 限制整个 Agent 闭环的最长执行时间，包含多轮模型请求和本地工具执行。
	// 取两分钟：正常一轮最多几十秒，留出余量同时避免无限挂起。
	agentTotalTimeout = 2 * time.Minute
)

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
			// 子命令跑完直接返回，不能落到下面的交互循环里。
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
			// 纯本地统计，不消耗任何接口额度。
			if err := runCheckCommand(os.Args[2:]); err != nil {
				fmt.Println("读取切块文件失败：", err)
				os.Exit(1)
			}
			return
		case "search":
			// search：读取 chunks 和向量缓存，对问题生成向量并输出 Top-K 检索结果。
			// 用来单独验证检索质量，不经过大模型。
			if err := runSearchCommand(os.Args[2:]); err != nil {
				fmt.Println("本地检索失败：", err)
				os.Exit(1)
			}
			return
		case "help", "-h", "--help":
			printUsage()
			return
		default:
			// 未知命令用退出码 2：和“运行失败”的 1 区分开，便于脚本判断。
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
	// 这里打印错误但不退出非零码：交互模式下的错误已经就地提示过，再改退出码没有意义。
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
	// 手写解析的好处是能明确拒绝未知参数，不会像某些库那样静默忽略拼写错误。
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "-dir", "--dir":
			// 覆盖知识库扫描目录。
			// i+1 越界说明命令写成了 `chunk -dir`，必须提示而不是用空值继续。
			if i+1 >= len(args) {
				return fmt.Errorf("%s 缺少参数", arg)
			}
			opts.KnowledgeDir = args[i+1]
			// 手动前进一步，跳过刚消费掉的值，否则它会被当作下一个 flag 再解析一遍。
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
	// map 的遍历顺序是随机的，这里只是为了看分布，不要求稳定。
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
// 这也就是为什么改了知识库要手动重跑 embed，否则向量和正文会对不上。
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
			// 用一个独立配置文件跑 embed，可以避免主服务的 Key 被误用。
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
	// 三项缺一不可：没有 Key 调不通，没有 BaseURL 不知道发哪，没有 Model 不知道用哪个模型。
	// 这里把三项一起判断，错误信息里直接给出示例文件位置，省一次来回。
	if cfg.Embedding.APIKey == "" || cfg.Embedding.BaseURL == "" || cfg.Embedding.Model == "" {
		return fmt.Errorf("配置文件 embedding 段不完整，请参考 configs/config.example.json 填写 api_key、base_url、model")
	}

	// 第四段：读取本地切块文件。没有 chunks.json 时应先执行 chunk，而不是直接调用 Embedding。
	chunkFile, err := rag.LoadChunks(chunkPath)
	if err != nil {
		return err
	}
	// 空切片文件属于异常状态，明确报错而不是“成功了但写了 0 条”。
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
	// BatchSize 控制每次请求带多少条文本，超时给 60 秒。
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
	// 整体给 10 分钟：一百多个片段分几批，正常几十秒就够，留足余量。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	// defer 保证函数返回时一定释放定时器，避免资源泄漏。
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
	// 写入用临时文件加原子重命名，避免中途失败留下半截缓存。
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
// 用途是核对切块结果：一共多少段、门店分布如何、每个来源文件切出了几段。
func runCheckCommand(args []string) error {
	// 第一段：设置默认读取路径和门店过滤条件；-in 可临时检查其他 chunks.json。
	path := rag.DefaultChunkOutPath
	// 空字符串表示不按门店过滤，统计全部。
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
	// 只有真的传了过滤条件才回显，避免误以为一直在过滤。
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
	// 某个文件 0 段不会出现在 map 里，所以如果发现某份资料“没出现”，多半是没被扫到。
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
	// 用切片收集而不是只取一个参数，是为了支持用户把问题拆成多个词写。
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
	// 这一步会把整份 chunks.json 和向量缓存读进内存，也会校验两者是否对得上。
	retriever, err := rag.NewRetriever(chunkPath, embeddingPath, embedder)
	if err != nil {
		return err
	}

	// 第六段：使用带超时的上下文执行检索，避免 Embedding 网络异常时命令无限等待。
	// 检索本身只算一次相似度，60 秒足够，主要时间花在请求查询向量上。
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
	// 一条都没命中时给出排查方向，而不是只打印个空列表。
	if len(results) == 0 {
		fmt.Println("没有命中可用 chunk，建议检查向量缓存、Embedding 维度或问题表述。")
		return nil
	}

	// 逐条输出：相似度、chunk 标识、来源信息和正文预览。
	for i, result := range results {
		fmt.Printf("\n[%d] 相似度：%.6f\n", i+1, result.Score)
		fmt.Printf("chunk_id：%s\n", result.ChunkID)
		fmt.Printf("来源：%s\n", result.SourceFile)
		// 标题、章节、门店都可能为空，为空就整行省略，输出更干净。
		if result.SourceTitle != "" {
			fmt.Printf("标题：%s\n", result.SourceTitle)
		}
		if result.Section != "" {
			fmt.Printf("章节：%s\n", result.Section)
		}
		if result.StoreID != "" {
			fmt.Printf("store_id：%s\n", result.StoreID)
		}
		// 正文里的换行会打乱终端排版，先压成单行。
		preview := strings.ReplaceAll(result.Content, "\n", " ")
		// 按 rune 截断到 240 字：中文按字节截会把字截成半个，显示成乱码。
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

	// 只带三个必需参数的最小客户端。
	client := llm.NewClient(llm.Options{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
	})

	// 内容先用变量接住，再取地址传给消息：Message 的 Content 是 *string，
	// 这样才能区分“内容为空字符串”和“根本没这个字段”。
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
	// 订单服务是内存数据，S0123 是预置的样例订单。
	orderSvc := service.NewOrderService()
	order, err := orderSvc.GetByID("S0123")
	if err != nil {
		return err
	}

	fmt.Println("查询订单结果：")
	utils.PrintJSON(order)

	// 退款服务用默认仓储，注意这会写到真实的本地数据文件里。
	refundSvc := service.NewRefundService(db.NewDefaultRefundRepository(), orderSvc)
	// 满额退 399，等于订单金额，验证边界。
	app, err := refundSvc.CreateApplication(service.RefundRequest{
		OrderID: "S0123",
		Amount:  399.00,
		Reason:  "商品质量问题",
	})
	if err != nil {
		return err
	}

	// 直接确认执行：这个演示跳过了人工确认环节，只用于本地验证。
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
	// 从下标 1 开始扫，跳过程序名本身。
	for i := 1; i < len(os.Args); i++ {
		// 只认 -user / --user 两种写法。
		if os.Args[i] != "-user" && os.Args[i] != "--user" {
			continue
		}
		// flag 在末尾说明用户忘了写名字。
		if i+1 >= len(os.Args) {
			return "", fmt.Errorf("-user 后面需要填写用户名，例如：go run ./cmd/agent -user 小明")
		}
		// 统一归一化，避免 “小明 ” 和 “小明” 被当成两个用户。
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
	// llm.NewClient 返回的是指针，后续每轮复用它，避免重复建立连接池。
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
		// 这里只提示不返回：没有知识库，订单和退款照样能用，属于降级而不是故障。
		fmt.Println("知识库未启用（订单与退款工具不受影响）：", retrieverErr)
	}
	// 第三个参数为 nil 时，注册表内部会跳过知识工具。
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
	// Get 在用户不存在时会新建一个空会话，所以首次使用也能直接聊。
	sess := store.Get(userID)
	fmt.Printf("当前用户：%s｜已恢复 %d 条历史消息\n", sess.UserID, sess.Len())

	// 对话服务与 HTTP 服务共用同一套逻辑：模型循环、工具执行、引用回填都在 chat 包里，
	// 命令行只负责读输入和打印结果。
	chatSvc, chatErr := chat.NewService(client, registry, store)
	if chatErr != nil {
		return chatErr
	}

	toolDefs := registry.Definitions() // 工具定义

	// 命令行输入扫描器。Windows 终端输入中文时使用默认编码，bufio 按行读取即可。
	scanner := bufio.NewScanner(os.Stdin) // 创建一个**标准输入读取器**
	// 默认单行上限只有 64KB，长文本会被截断并报错；这里把上限提到 1MB。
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
		// 注意下面每条分支都要 cancel，否则定时器会一直挂着到超时为止。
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
			// 先释放定时器再判断错误，保证不会漏掉任何退出路径。
			cancel()
			if turnErr != nil {
				fmt.Println("动作处理失败：", turnErr)
			}
			// 动作改动了会话历史，无论成功都要落盘。
			saveSession(store, sess)
			continue
		}

		// 普通文本交给对话服务：模型循环、工具执行、引用回填和会话落盘都在服务里完成。
		result, turnErr := chatSvc.Chat(ctx, chat.Request{SessionID: userID, Message: rawInput})
		cancel()
		if turnErr != nil {
			fmt.Println("本轮处理失败：", turnErr)
			continue
		}
		// 服务只返回结果不打印，所以这里要显式输出回答正文，否则会出现“有来源没答案”。
		fmt.Println("\n=== 最终回答 ===")
		fmt.Println(result.Answer)
		printCitations(result.Citations)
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
	// 理论上不会为空（至少有一个 "/"），但保持防御一致性。
	if len(parts) == 0 {
		return agent.UserInput{}, false, nil
	}

	// 命令部分不区分大小写，/Confirm 和 /confirm 等价。
	command := strings.ToLower(parts[0])
	switch command {
	case "/confirm", "/cancel":
		// 按钮动作必须携带申请 ID，不能根据当前对话猜测。
		if len(parts) < 2 || strings.TrimSpace(parts[1]) == "" {
			return agent.UserInput{}, true, fmt.Errorf("%s 后需要填写 application_id，例如：%s RA-123456", command, command)
		}

		// 默认按确认处理，只有明确是 /cancel 才切换。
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
	// 这样历史里的记录和“模型自己调工具”长得一样，下一轮引用时不会出现断档。
	toolName := "confirmRefund"
	if input.Action == agent.ActionCancelRefund {
		toolName = "cancelRefund"
	}
	// 用纳秒时间戳拼 call_id，保证同一进程内多条动作也不会撞。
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
	// 取地址传给 Content，表示这条消息有内容（哪怕是空串）。
	toolContent := string(resultJSON)
	sess.Append(llm.Message{
		Role:       "tool",
		Name:       toolName,
		ToolCallID: callID,
		Content:    &toolContent,
	})

	// 动作完成后请求模型，让模型根据真实工具结果生成最终说明。
	// 历史要按条数上限裁剪，否则长会话会顶到上下文长度限制。
	req := llm.ChatRequest{
		Messages: sess.MessagesForModel(session.DefaultMaxMessages),
		Tools:    toolDefs,
	}
	resp, err := client.Chat(ctx, req)
	if err != nil {
		return err
	}

	// 模型偶尔不返回文本（比如还想继续调工具），这里给一个兜底文案。
	answer := strings.TrimSpace(resp.Content)
	if answer == "" {
		answer = "动作已处理，但模型没有返回说明。"
	}
	// 把最终说明也写进历史，下一轮模型才知道自己刚说过什么。
	sess.Append(llm.Message{
		Role:    "assistant",
		Content: &answer,
	})

	fmt.Println("\n=== 动作处理结果 ===")
	fmt.Println(answer)
	return nil
}

// buildKnowledgeRetriever 构造知识库检索器，启动时调用一次。
//
// 返回错误表示知识库不可用（Embedding 未配置或本地缓存缺失），
// 由调用方决定是否跳过知识工具，不影响订单与退款工具。
func buildKnowledgeRetriever(cfg *config.Config) (*rag.Retriever, error) {
	// 配置为空说明上游没加载成功，直接拒绝，避免后面空指针。
	if cfg == nil {
		return nil, fmt.Errorf("配置为空")
	}
	// 三项配置缺一不可，缺了就不可能把问题转成向量。
	if strings.TrimSpace(cfg.Embedding.APIKey) == "" ||
		strings.TrimSpace(cfg.Embedding.BaseURL) == "" ||
		strings.TrimSpace(cfg.Embedding.Model) == "" {
		return nil, fmt.Errorf("embedding 配置不完整")
	}

	// 查询向量也用同一个客户端，和离线生成向量时保持模型一致。
	// 模型或维度不一致，缓存里的向量和查询向量就不在同一个空间里，相似度会完全失真。
	embedder := llm.NewEmbeddingClient(llm.EmbeddingOptions{
		APIKey:    cfg.Embedding.APIKey,
		BaseURL:   cfg.Embedding.BaseURL,
		Model:     cfg.Embedding.Model,
		Dimension: cfg.Embedding.Dimension,
		BatchSize: cfg.Embedding.BatchSize,
		Timeout:   60 * time.Second,
	})
	// 这里会把两个缓存文件读进内存，文件缺失或损坏都会返回错误。
	return rag.NewRetriever(rag.DefaultChunkOutPath, rag.DefaultEmbeddingOutPath, embedder)
}

// printCitations 在终端展示模型实际引用的文档和章节。
// 只打印能回填到来源的编号，模型编出来的编号不会出现在这里。
func printCitations(citations []chat.Citation) {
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
		// 编号就是知识库里的固定片段 ID，和模型回答里的 [n] 一一对应。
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

	// 这句里同时带了订单号、金额和原因，用来观察模型会不会把参数拆对。
	day3Content := "我想查询订单信息，订单号是 S0123，退款金额是 5 元，退款原因是商品有瑕疵。"

	// 这里装配真实工具集，但下面只校验是否注册，不真正执行。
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
	// 调试打印放在错误判断之前，请求失败时也能看到实际发出去的内容。
	utils.DD("请求体：", msg)
	utils.DD("大模型返回：", resp)
	if err != nil {
		return err
	}

	fmt.Println("=== finish_reason ===")
	fmt.Println(resp.FinishReason)

	fmt.Println("\n=== 模型最终文本 ===")
	// 返回 tool_calls 时通常没有正文，这是正常的，不是出错。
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
