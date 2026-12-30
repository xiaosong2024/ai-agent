// Package api 提供 Agent 的 HTTP 接入层。
//
// 这一层只负责三件事：把请求体解析成业务入参、调用 chat.Service、把结果或错误写成 JSON。
// 模型轮次循环、工具执行、引用回填全部在 chat 包里，所以换 Web 框架时业务代码一行都不用改。
//
// 当前只实现非流式的 POST /chat；SSE 流式输出、API Key 真实校验留到后续迭代。
package api

import (
	// context 用来把“请求超时”和“客户端断开”这两个信号传给下游的模型调用与工具执行。
	"context"
	// net/http 提供标准状态码常量，避免手写数字。
	"net/http"
	// strings 用于清理地址两端的空白字符。
	"strings"
	// time 用来声明请求超时时长。
	"time"

	// gin 是第三方 Web 框架，负责路由匹配、参数解析和 JSON 响应。
	"github.com/gin-gonic/gin"

	// chat 是业务核心：唯一的对话入口。
	"ai-agent/internal/chat"
)

const (
	// requestTimeout 是单次对话请求的处理上限。
	// 一轮回答内部可能包含多次模型调用和多次工具执行，比普通接口慢得多，所以留 3 分钟。
	// 超过这个时间，context 会被取消，模型请求和工具执行都会收到信号并中断，避免请求一直挂着。
	requestTimeout = 3 * time.Minute

	// apiKeyHeader 是预留给鉴权的请求头名称。
	// 现在只读取不校验，等鉴权中间件接入后改成真实校验，协议不用变。
	apiKeyHeader = "X-API-Key"
)

// Server 把对话服务包装成 HTTP 服务。
// 它持有业务服务和 Gin 引擎两个对象：前者干活，后者管路由和协议。
type Server struct {
	// svc 是唯一的业务入口，所有对话逻辑都通过它触发。
	svc *chat.Service
	// engine 是 Gin 的路由引擎，对外暴露给测试或追加路由使用。
	engine *gin.Engine
}

// chatRequestBody 是 POST /chat 的请求体结构。
//
// 只暴露业务必需的输入：谁在说话（SessionID）、说了什么（Message）。
// 模型选型、温度、检索条数这些策略留在服务端，不开放给调用方，避免成本和质量失控。
type chatRequestBody struct {
	// SessionID 当前就是用户标识：一个用户只有一个会话，所以两者合一。
	// 将来支持一个用户多会话时，这里会拆成 user_id + session_id 两个字段。
	SessionID string `json:"session_id"`
	// Message 是用户这一轮说的话，服务端自己维护，不用客户端回传整段历史。
	Message string `json:"message"`
}

// NewServer 构造 HTTP 服务并注册路由。
//
// 传入的 svc 必须已经完成装配（模型客户端、工具注册表、会话存储都在里面），
// 这里不再做任何依赖检查，空指针问题会在第一次请求时暴露。
func NewServer(svc *chat.Service) *Server {
	// 用 gin.New() 而不是 gin.Default()：只要崩溃恢复，不要它默认的访问日志，
	// 日志由我们自己的部署环境决定格式，避免两套日志混在一起。
	engine := gin.New()
	// Recovery 中间件负责兜住处理函数里的 panic，把它转成 500，
	// 否则一个请求里的空指针会直接拖垮整个进程。
	engine.Use(gin.Recovery())

	// 先把 Server 建出来，下面注册路由时要引用它的方法。
	s := &Server{svc: svc, engine: engine}

	// 健康检查接口：只回答“进程活着”，不检查模型、知识库这些下游是否可用。
	// 负载均衡和容器探针用它判断要不要把流量打进来。
	engine.GET("/healthz", func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"status": "ok"})
	})
	// 对话接口：唯一真正消耗模型的入口。
	engine.POST("/chat", s.handleChat)

	return s
}

// Engine 暴露底层的 Gin 引擎。
// 测试可以用它做 httptest 注入，后续也可以在上面追加路由，而不必改动 NewServer。
func (s *Server) Engine() *gin.Engine {
	return s.engine
}

// Run 在指定地址上启动 HTTP 服务。
// 地址为空时退回到 :8080，避免配置漏填导致监听失败。
func (s *Server) Run(addr string) error {
	// 清掉两端空白，防止配置里多一个空格导致地址非法。
	if strings.TrimSpace(addr) == "" {
		addr = ":8080"
	}
	// Run 会阻塞直到进程退出，返回的错误通常是端口被占用。
	return s.engine.Run(addr)
}

// handleChat 处理一次对话请求。
//
// 流程：读鉴权头（暂不校验）→ 解析 JSON → 派生带超时的 context → 调用业务 → 写响应。
// 每一步失败都立刻返回，绝不让半成品请求继续往下走。
func (s *Server) handleChat(c *gin.Context) {
	// 鉴权头现在只读取、不校验。
	// 这样做的目的是先把协议位置占住：以后加校验时客户端不用改，服务端也不用动路由。
	// 用 _ 显式丢弃返回值，避免“读了个没用的东西”被静态检查报错。
	_ = c.GetHeader(apiKeyHeader)

	// 声明请求体变量。Gin 会把 JSON 反序列化到这个结构体里。
	var body chatRequestBody
	// ShouldBindJSON 只返回错误，不自动中断请求，所以状态码和文案由我们自己决定。
	// 它读的是请求体流，读完即到底，这里失败也没法重读，只能直接报错。
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求体不是合法的 JSON：" + err.Error()})
		return
	}

	// 在请求自带的 context 上派生子 context，并加一个总超时。
	// 拿 c.Request.Context() 当父级的好处：客户端一断开，这里会级联取消，
	// 下游的模型调用和工具执行能立刻停下，不会白烧 token。
	ctx, cancel := context.WithTimeout(c.Request.Context(), requestTimeout)
	// defer 保证函数退出时释放定时器，否则 context 链和定时器会泄漏（go vet 的 lostcancel 就是查这个）。
	defer cancel()

	// 把 HTTP 入参翻译成业务入参，然后交给唯一的对话入口。
	// 这一层转换是 api 包和 chat 包之间唯一的数据契约，两边可以独立演进。
	result, err := s.svc.Chat(ctx, chat.Request{
		SessionID: body.SessionID,
		Message:   body.Message,
	})
	// 出错时统一返回 500。
	// 注意这里把内部错误原文直接吐给了客户端，里面可能带模型 API 报错或本地路径，
	// 属于现阶段为了调试方便的妥协；上线前应改成通用文案 + 服务端日志留细节。
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// 成功时直接把 Result 序列化输出，字段包括回答、引用、工具调用摘要和轮次。
	// Content-Type 由 Gin 自动设置成 application/json; charset=utf-8。
	c.JSON(http.StatusOK, result)
}
