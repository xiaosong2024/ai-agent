// Package main 是 Agent 的 HTTP 服务入口。
//
// 它和 cmd/agent 是同一套能力的两种外壳：一样装配模型客户端、业务服务、工具注册表和会话存储，
// 区别只在于输入输出方式——这里不读命令行，而是对外提供 POST /chat。
// 真正的对话逻辑不在这个文件里，全部通过 chat.Service 调用。
package main

import (
	// fmt 用于打印启动失败的直接提示。
	"fmt"
	// log 用于输出带时间戳的运行日志，适合长期运行的服务。
	"log"
	// os 用来在启动失败时以非零状态码退出，让部署系统能感知到。
	"os"
	// strings 用于清理配置里的监听地址空白。
	"strings"
	// time 用于给 Embedding 客户端设置单次请求超时。
	"time"

	// api 是 HTTP 接入层，负责路由和请求/响应编解码。
	"ai-agent/internal/api"
	// chat 是业务核心，封装一轮完整对话。
	"ai-agent/internal/chat"
	// config 负责读取配置文件，包含模型、Embedding 和服务三部分。
	"ai-agent/internal/config"
	// db 提供退款单的本地持久化实现。
	"ai-agent/internal/db"
	// llm 封装对话模型和向量模型的 HTTP 调用。
	"ai-agent/internal/llm"
	// rag 是检索增强模块，负责加载切片和向量缓存。
	"ai-agent/internal/rag"
	// service 提供订单与退款两项业务能力。
	"ai-agent/internal/service"
	// session 负责会话历史的内存结构与落盘。
	"ai-agent/internal/session"
	// tools 汇总所有可被模型调用的工具，并提供默认注册表。
	"ai-agent/internal/tool/tools"
)

// main 只做一件事：跑 run，失败就打印原因并以状态码 1 退出。
// 把实际逻辑放进 run 是为了让 defer 能正常执行，也方便以后写测试。
func main() {
	// 启动失败通常是配置缺失、端口占用或缓存文件损坏，这类问题必须让人一眼看到。
	if err := run(); err != nil {
		fmt.Println("服务启动失败：", err)
		os.Exit(1)
	}
}

// run 按依赖顺序装配整个服务，最后启动 HTTP 监听。
//
// 装配顺序体现了依赖关系：配置 → 模型客户端 → 业务服务 → 知识库检索器 → 工具注册表
// → 会话存储 → 对话服务 → HTTP 服务。任何一个前置依赖没准备好，后面都无从谈起。
func run() error {
	// 第一步：读配置。缺 key、缺 base_url 都在这里就报错，不会带到运行时。
	cfg, err := config.Load(config.DefaultPath)
	if err != nil {
		return err
	}

	// 对话模型客户端：只保存连接参数，真正的请求在每次 Chat 调用时发出。
	client := llm.NewClient(llm.Options{
		APIKey:  cfg.DeepSeek.APIKey,
		BaseURL: cfg.DeepSeek.BaseURL,
		Model:   cfg.DeepSeek.Model,
	})

	// 业务服务：订单查询与退款流程，退款申请落本地 JSON 文件。
	// 订单服务是只读的模拟数据源，退款服务会写文件，两者通过订单号关联。
	orderSvc := service.NewOrderService()
	refundSvc := service.NewRefundService(db.NewDefaultRefundRepository(), orderSvc)

	// 知识库检索器构造失败只降级，不阻断服务启动：订单与退款工具仍可用。
	// 这是有意的设计——知识库依赖外部的向量模型和本地缓存，它挂了不该让整个客服系统不可用。
	retriever, retrieverErr := buildKnowledgeRetriever(cfg)
	// 降级时打日志说明原因，方便排查是配置问题还是缓存文件问题。
	if retrieverErr != nil {
		log.Printf("知识库未启用（订单与退款工具不受影响）：%v", retrieverErr)
	}

	// 工具注册表把“模型能调用的能力”集中装配。
	// 检索器为 nil 时，知识工具不会被注册，模型自然也就不会调用它。
	registry, err := tools.NewDefaultRegistry(orderSvc, refundSvc, retriever)
	// 这一步失败说明工具定义本身有问题（比如名字重复、参数 schema 非法），必须中止启动。
	if err != nil {
		return err
	}

	// 会话存储：所有会话历史都在一个 JSON 文件里，启动时加载进内存，每轮结束回写。
	store, err := session.NewStore(session.DefaultStorePath)
	// 存储初始化失败意味着历史无法读写，多轮对话和引用回填都会失效，所以直接中止。
	if err != nil {
		return err
	}

	// 构造对话服务。到这一步，模型、工具、存储三样都已就绪。
	chatSvc, err := chat.NewService(client, registry, store)
	if err != nil {
		return err
	}

	// 监听地址优先取配置，没配就用默认的 :8080。
	addr := strings.TrimSpace(cfg.Server.Addr)
	if addr == "" {
		addr = config.DefaultServerAddr
	}

	// 最后一步：把业务服务包进 HTTP 层并开始监听。
	// Run 是阻塞调用，正常情况下不会返回；返回就意味着进程要退出了。
	server := api.NewServer(chatSvc)
	log.Printf("Agent HTTP 服务监听 %s，接口：POST /chat、GET /healthz", addr)
	return server.Run(addr)
}

// buildKnowledgeRetriever 构造知识库检索器，整个进程只构造一次。
//
// 它同时加载两份本地缓存：切片文件（chunks.json）和向量文件（chunks.embeddings.json）。
// 任意一份缺失或不完整都会返回错误，由调用方决定降级。
// 这里刻意返回 error 而不是直接 panic：知识库是增强能力，不是系统生死线。
func buildKnowledgeRetriever(cfg *config.Config) (*rag.Retriever, error) {
	// 防御性检查：理论上 cfg 不会为 nil，但显式判断能让错误信息更清楚。
	if cfg == nil {
		return nil, fmt.Errorf("配置为空")
	}
	// 向量模型的三项参数缺一不可，缺了就无法把查询文本转成向量，检索无从谈起。
	if strings.TrimSpace(cfg.Embedding.APIKey) == "" ||
		strings.TrimSpace(cfg.Embedding.BaseURL) == "" ||
		strings.TrimSpace(cfg.Embedding.Model) == "" {
		return nil, fmt.Errorf("embedding 配置不完整")
	}

	// 构造向量客户端。批量大小和维度来自配置，超时固定 60 秒：
	// 单次向量请求只处理一条查询文本，不会很慢，超时设长了反而拖住整体响应。
	embedder := llm.NewEmbeddingClient(llm.EmbeddingOptions{
		APIKey:    cfg.Embedding.APIKey,
		BaseURL:   cfg.Embedding.BaseURL,
		Model:     cfg.Embedding.Model,
		Dimension: cfg.Embedding.Dimension,
		BatchSize: cfg.Embedding.BatchSize,
		Timeout:   60 * time.Second,
	})
	// NewRetriever 会读取两份缓存并建立“切片 ID ↔ 向量”的索引，失败原因会原样带回。
	return rag.NewRetriever(rag.DefaultChunkOutPath, rag.DefaultEmbeddingOutPath, embedder)
}
