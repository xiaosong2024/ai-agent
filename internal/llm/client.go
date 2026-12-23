// Package llm 封装对 DeepSeek Chat Completions 接口的调用。
// 对外只暴露：构造客户端 NewClient，以及发一轮对话 Chat。
package llm

import (
	"ai-agent/internal/tool"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

const (
	defaultBaseURL = "https://api.deepseek.com" // 配置未填 base_url 时使用
	defaultModel   = "deepseek-flash"           // 配置未填 model 时使用
	defaultTimeout = 60 * time.Second           // 整次 HTTP 请求（含等待模型生成）的上限
)

// Message 是一条对话消息，对应接口里 messages 数组的元素。
// Role 常见取值：system（系统设定）、user（用户）、assistant（模型回复）、tool（工具结果）。
type Message struct {
	Role       string     `json:"role"`
	Content    *string    `json:"content,omitempty"`
	Name       string     `json:"name,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	Reasoning  string     `json:"reasoning_content,omitempty"`
}

// ToolCall 表示模型返回的一次工具调用指令。
type ToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction 包含工具名和 JSON 字符串形式的参数。
type ToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// Options 是创建客户端时由调用方传入的参数，通常来自配置文件。
type Options struct {
	APIKey  string // Authorization: Bearer <APIKey>
	BaseURL string // 例如 https://api.deepseek.com
	Model   string // 例如 deepseek-flash
}

// Client 保存一次对话所需的连接信息。
// 字段小写，避免包外直接改；只能通过 NewClient 构造。
type Client struct {
	apiKey  string
	baseURL string
	model   string
	http    *http.Client // 带超时，避免请求一直挂起
}

// NewClient 根据 Options 构造客户端。
// BaseURL、Model 为空时补上默认值；Timeout 固定为 60 秒。
func NewClient(opt Options) *Client {
	baseURL := opt.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	model := opt.Model
	if model == "" {
		model = defaultModel
	}

	return &Client{
		apiKey:  opt.APIKey,
		baseURL: baseURL,
		model:   model,
		http:    &http.Client{Timeout: defaultTimeout},
	}
}

// ChatRequest 是一次带工具定义的对话请求。
// Tools 用 any，是为了直接传入 []tool.Tool。
// Go 不允许把 []tool.Tool 当成 []any 使用，所以这里不能写成 []any。
type ChatRequest struct {
	Messages []Message
	Tools    []tool.Tool
}

// ChatResponse 只保留当前学习阶段需要的字段。
// 这样上层 Agent 循环不需要直接处理 DeepSeek 原始 JSON 结构。
type ChatResponse struct {
	Content      string
	Reasoning    string
	ToolCalls    []ToolCall
	FinishReason string
}

// MessageContent 返回消息文本内容；content 为 null 时返回空字符串。
// 工具调用消息的 content 可能为 nil，因此这里统一做判空，避免调用方解引用空指针。
func (m Message) MessageContent() string {
	if m.Content == nil {
		return ""
	}
	return *m.Content
}

// Chat 发送一轮非流式对话，返回模型回复和可能的工具调用。
//
// 调用方通过 ctx 控制超时或取消；req.Messages 必须包含完整对话历史，
// req.Tools 为可选的工具定义。当前实现只取响应中的第一个 choice。
func (c *Client) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	// 第一段：把对外请求结构转换成 DeepSeek /chat/completions 的协议结构并序列化。
	payload, err := json.Marshal(chatRequest{
		Model:    c.model,
		Messages: req.Messages,
		Tools:    req.Tools,
	})

	// 学习阶段保留请求体打印，方便观察模型实际收到的 messages 和 tools。
	tool.DD(chatRequest{
		Model:    c.model,
		Messages: req.Messages,
		Tools:    req.Tools,
	})
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}

	// 第二段：创建 HTTP 请求。NewRequestWithContext 让 ctx 的超时/取消能够传递到底层请求。
	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		c.baseURL+"/chat/completions",
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	// 第三段：发送请求。c.http 已设置整体超时，避免模型长时间不返回时 goroutine 一直挂起。
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	defer resp.Body.Close()

	// 第四段：读取原始响应体。JSON 解析失败或 HTTP 状态码异常时，都需要保留原始内容用于排错。
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	// 第五段：解析响应 JSON。
	var parsed chatResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}

	// 第六段：检查业务错误和 HTTP 状态码。DeepSeek 可能在 HTTP 200 下返回业务错误结构，因此先检查 parsed.Error。
	if parsed.Error != nil {
		return nil, fmt.Errorf("DeepSeek 返回错误: %s", parsed.Error.Message)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DeepSeek HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	if len(parsed.Choices) == 0 {
		return nil, fmt.Errorf("响应中没有 choices")
	}

	// 第七段：当前学习阶段只处理第一个候选回答；多候选、流式输出后续再扩展。
	choice := parsed.Choices[0]
	return &ChatResponse{
		Content:      choice.Message.MessageContent(),
		Reasoning:    choice.Message.Reasoning,
		ToolCalls:    choice.Message.ToolCalls,
		FinishReason: choice.FinishReason,
	}, nil
}

// chatRequest 是发给 /chat/completions 的请求体（包内私有，调用方不用关心协议细节）。
type chatRequest struct {
	Model    string    `json:"model"`
	Messages []Message `json:"messages"`
	Tools    any       `json:"tools,omitempty"`
}

// chatResponse 是接口返回的 JSON。
type chatResponse struct {
	Choices []struct {
		FinishReason string  `json:"finish_reason"`
		Message      Message `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}
