// Package api 提供 Agent 的 HTTP 接口。
//
// 当前只做非流式的 POST /chat：接收一条用户消息，返回回答、来源引用和工具调用摘要。
// SSE 流式、API Key 真实校验、门店级数据绑定按计划在后续几天接入。
package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"ai-agent/internal/chat"
)

const (
	// requestTimeout 是单次对话请求的处理上限，与 Agent 内部的多轮模型调用相比留有余量。
	requestTimeout = 3 * time.Minute

	// apiKeyHeader 是预留给后续鉴权的请求头，当前只读取不校验。
	apiKeyHeader = "X-API-Key"
)

// Server 把对话服务包装成 HTTP 服务。
type Server struct {
	svc    *chat.Service
	engine *gin.Engine
}

// chatRequestBody 是 POST /chat 的请求体。
type chatRequestBody struct {
	SessionID string `json:"session_id"`
	StoreID   string `json:"store_id"`
	Message   string `json:"message"`
}

// NewServer 构造 HTTP 服务并注册路由。
func NewServer(svc *chat.Service) *Server {
	engine := gin.New()
	engine.Use(gin.Recovery())

	s := &Server{svc: svc, engine: engine}

	engine.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	engine.POST("/chat", s.handleChat)

	return s
}

// Engine 返回底层 Gin 引擎，便于测试注入或追加路由。
func (s *Server) Engine() *gin.Engine {
	return s.engine
}

// Run 在 addr 上启动服务。addr 为空时监听 :8080。
func (s *Server) Run(addr string) error {
	if strings.TrimSpace(addr) == "" {
		addr = ":8080"
	}
	return s.engine.Run(addr)
}

// handleChat 处理一次对话请求。
func (s *Server) handleChat(c *gin.Context) {
	// API Key 暂时只读取、不校验：按计划由后续的鉴权中间件接管，
	// 这里先把请求头的入口留出来，避免以后改协议。
	_ = c.GetHeader(apiKeyHeader)

	var body chatRequestBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法的 JSON：" + err.Error()})
		return
	}

	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	defer cancel()

	result, err := s.svc.Chat(ctx, chat.Request{
		SessionID: body.SessionID,
		StoreID:   body.StoreID,
		Message:   body.Message,
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, result)
}
