// Package main 启动 Agent 的 HTTP 服务。
//
// 它是 cmd/agent 的服务版入口：一样装配模型客户端、业务服务、工具注册表和会话存储，
// 但不再读命令行输入，而是对外提供 POST /chat。
package main

import (
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"ai-agent/internal/api"
	"ai-agent/internal/chat"
	"ai-agent/internal/config"
	"ai-agent/internal/db"
	"ai-agent/internal/llm"
	"ai-agent/internal/rag"
	"ai-agent/internal/service"
	"ai-agent/internal/session"
	"ai-agent/internal/tool/tools"
)

func main() {
	if err := run(); err != nil {
		fmt.Println("服务启动失败：", err)
		os.Exit(1)
	}
}

func run() error {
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

	// 知识库检索器构造失败只降级，不阻断服务启动：订单与退款工具仍可用。
	retriever, retrieverErr := buildKnowledgeRetriever(cfg)
	if retrieverErr != nil {
		log.Printf("知识库未启用（订单与退款工具不受影响）：%v", retrieverErr)
	}

	registry, err := tools.NewDefaultRegistry(orderSvc, refundSvc, retriever)
	if err != nil {
		return err
	}

	store, err := session.NewStore(session.DefaultStorePath)
	if err != nil {
		return err
	}

	chatSvc, err := chat.NewService(client, registry, store)
	if err != nil {
		return err
	}

	addr := strings.TrimSpace(cfg.Server.Addr)
	if addr == "" {
		addr = config.DefaultServerAddr
	}

	server := api.NewServer(chatSvc)
	log.Printf("Agent HTTP 服务监听 %s，接口：POST /chat、GET /healthz", addr)
	return server.Run(addr)
}

// buildKnowledgeRetriever 构造知识库检索器，启动时调用一次。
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
