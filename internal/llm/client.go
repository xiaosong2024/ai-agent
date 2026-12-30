// Package llm 封装对 DeepSeek Chat Completions 接口的调用。
// 对外只暴露：构造客户端 NewClient，以及发一轮对话 Chat。
//
// 这一层的作用是把 HTTP 协议细节挡在业务之外：上层只关心“给历史、拿回答”，
// 不需要知道请求怎么拼、鉴权头怎么加、错误怎么判。
package llm

import (
	// tool 提供工具定义结构，请求体里要原样带上。
	"ai-agent/internal/tool"
	// bytes 把 JSON 字节包成请求体读取器，也用于打印响应内容。
	"bytes"
	// context 让超时和取消能穿透到 HTTP 请求层。
	"context"
	// encoding/json 负责请求序列化和响应解析。
	"encoding/json"
	// fmt 包装错误信息。
	"fmt"
	// io 读取响应体。
	"io"
	// net/http 发送 HTTP 请求。
	"net/http"
	// time 声明超时时长。
	"time"
)

const (
	// defaultBaseURL 是配置未填 base_url 时使用的地址。
	defaultBaseURL = "https://api.deepseek.com"
	// defaultModel 是配置未填 model 时使用的模型名。
	defaultModel = "deepseek-flash"
	// defaultTimeout 是整次 HTTP 请求的上限，包含等待模型生成的全部时间。
	// 设 60 秒是因为非流式调用要等模型把整段回答写完才返回，短了容易误杀。
	defaultTimeout = 60 * time.Second
)

// Message 是一条对话消息，对应接口里 messages 数组的元素。
// Role 常见取值：system（系统设定）、user（用户）、assistant（模型回复）、tool（工具结果）。
type Message struct {
	// Role 决定这条消息在对话中的身份，协议对这一字段有严格约束。
	Role string `json:"role"`
	// Content 用指针是因为工具调用类的 assistant 消息 content 为 null，
	// 用值类型无法区分“空字符串”和“不存在”。
	Content *string `json:"content,omitempty"`
	// Name 在部分场景用于标识工具名，配合 tool 角色使用。
	Name string `json:"name,omitempty"`
	// ToolCallID 是 tool 消息用来和对应调用配对的 ID。
	ToolCallID string `json:"tool_call_id,omitempty"`
	// ToolCalls 只在 assistant 消息里出现，表示模型要求调用哪些工具。
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// Reasoning 保存模型的推理过程字段，部分模型会返回。
	Reasoning string `json:"reasoning_content,omitempty"`
}

// ToolCall 表示模型返回的一次工具调用指令。
type ToolCall struct {
	// ID 由模型生成，回传工具结果时必须原样带上，否则配对失败。
	ID string `json:"id"`
	// Type 当前恒为 function。
	Type string `json:"type"`
	// Function 是具体的工具名和参数。
	Function ToolCallFunction `json:"function"`
}

// ToolCallFunction 包含工具名和 JSON 字符串形式的参数。
// 注意 Arguments 是字符串而不是对象：模型返回的就是一段 JSON 文本，
// 服务端不替它解析，交给具体工具去反序列化。
type ToolCallFunction struct {
	// Name 是要调用的工具名。
	Name string `json:"name"`
	// Arguments 是 JSON 字符串形式的参数。
	Arguments string `json:"arguments"`
}

// Options 是创建客户端时由调用方传入的参数，通常来自配置文件。
type Options struct {
	// APIKey 用于 Authorization 头的 Bearer 认证。
	APIKey string // Authorization: Bearer <APIKey>
	// BaseURL 是接口根地址，不含具体路径。
	BaseURL string // 例如 https://api.deepseek.com
	// Model 是模型名。
	Model string // 例如 deepseek-flash
}

// Client 保存一次对话所需的连接信息。
// 字段小写，避免包外直接改；只能通过 NewClient 构造。
type Client struct {
	// apiKey 是鉴权密钥，只在发请求时用到。
	apiKey string
	// baseURL 是接口根地址，发请求时拼上 /chat/completions。
	baseURL string
	// model 是模型名，每次请求都会带上。
	model string
	// http 是带超时的客户端，避免请求一直挂起占住 goroutine。
	http *http.Client // 带超时，避免请求一直挂起
}

// NewClient 根据 Options 构造客户端。
// BaseURL、Model 为空时补上默认值；Timeout 固定为 60 秒。
func NewClient(opt Options) *Client {
	// 地址为空时用默认值，保证配置只填 key 也能跑起来。
	baseURL := opt.BaseURL
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	// 模型名同理。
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
// 它是包对外的入参结构，和协议里的请求体分开，避免协议字段外泄到业务层。
type ChatRequest struct {
	// Messages 是完整对话历史，必须按时间顺序排列。
	Messages []Message
	// Tools 是可选的工具定义，为空表示这次对话不允许调用工具。
	Tools []tool.Definition
}

// ChatResponse 只保留当前学习阶段需要的字段。
// 这样上层 Agent 循环不需要直接处理 DeepSeek 原始 JSON 结构。
type ChatResponse struct {
	// Content 是模型返回的文本，可能为空（比如只返回了工具调用）。
	Content string
	// Reasoning 是推理过程内容，部分模型会返回。
	Reasoning string
	// ToolCalls 是模型要求执行的工具调用，为空表示这是最终回答。
	ToolCalls []ToolCall
	// FinishReason 是结束原因，例如 stop、tool_calls，调试时很有用。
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
	// 注意 Tools 声明为 any，就是为了直接透传 tool.Definition 切片，不做二次转换。
	payload, err := json.Marshal(chatRequest{
		Model:    c.model,
		Messages: req.Messages,
		Tools:    req.Tools,
	})

	// 序列化失败通常意味着消息里含有不可表示的字段，属于代码问题。
	if err != nil {
		return nil, fmt.Errorf("序列化请求失败: %w", err)
	}

	// 第二段：创建 HTTP 请求。NewRequestWithContext 让 ctx 的超时/取消能够传递到底层请求。
	// 这一步是本包最关键的一行：没有它，上游的 3 分钟超时就管不到模型调用。
	httpReq, err := http.NewRequestWithContext(
		ctx,
		http.MethodPost,
		c.baseURL+"/chat/completions",
		bytes.NewReader(payload),
	)
	if err != nil {
		return nil, fmt.Errorf("创建请求失败: %w", err)
	}
	// 两个必需的头部：声明内容类型、带上 Bearer 密钥。
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	// 第三段：发送请求。c.http 已设置整体超时，避免模型长时间不返回时 goroutine 一直挂起。
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("请求失败: %w", err)
	}
	// 无论后续成功失败都要关闭响应体，否则连接不会复用、句柄会泄漏。
	defer resp.Body.Close()

	// 第四段：读取原始响应体。JSON 解析失败或 HTTP 状态码异常时，都需要保留原始内容用于排错。
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取响应失败: %w", err)
	}

	// 第五段：解析响应 JSON。
	// 注意这一步在检查状态码之前：因为接口在 200 时也可能返回业务错误结构，
	// 先解析才能读到那个 error 字段。
	var parsed chatResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析响应失败: %w", err)
	}

	// 第六段：检查业务错误和 HTTP 状态码。DeepSeek 可能在 HTTP 200 下返回业务错误结构，因此先检查 parsed.Error。
	if parsed.Error != nil {
		return nil, fmt.Errorf("DeepSeek 返回错误: %s", parsed.Error.Message)
	}
	// 非 200 说明是协议层或网关层问题，把原始响应体带上便于定位。
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("DeepSeek HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	// choices 为空说明响应结构不符合预期，属于异常情况。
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
	// Model 是模型名。
	Model string `json:"model"`
	// Messages 是对话历史。
	Messages []Message `json:"messages"`
	// Tools 用 any 是为了原样透传工具定义切片，omitempty 保证不出工具时不发这个字段。
	Tools any `json:"tools,omitempty"`
}

// chatResponse 是接口返回的 JSON。
// 只声明用得到的字段，其余字段被忽略，这样接口加字段不会影响解析。
type chatResponse struct {
	// Choices 是候选回答列表，当前只取第一个。
	Choices []struct {
		// FinishReason 是结束原因。
		FinishReason string `json:"finish_reason"`
		// Message 是回答消息，结构和请求里的消息一致。
		Message Message `json:"message"`
	} `json:"choices"`
	// Error 是业务错误，可能出现在 HTTP 200 的响应里。
	Error *struct {
		// Message 是错误描述。
		Message string `json:"message"`
		// Type 是错误类型，用于分类。
		Type string `json:"type"`
	} `json:"error,omitempty"`
}
