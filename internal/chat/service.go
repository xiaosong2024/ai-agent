// Package chat 封装 Agent 的一轮对话能力。
//
// 它把原来写在命令行里的模型循环、工具执行和引用回填抽出来，
// 让命令行和 HTTP 接口共用同一套逻辑：接口只负责解析请求、调用 Chat、写响应。
package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"ai-agent/internal/llm"
	"ai-agent/internal/session"
	"ai-agent/internal/tool"
	"ai-agent/internal/tool/tools"
)

const (
	// MaxAgentRounds 限制一轮对话最多调用模型的次数，避免模型持续返回 tool_calls 造成死循环。
	MaxAgentRounds = 10

	// MaxToolRetries 限制同一个工具连续失败后的修正次数。
	MaxToolRetries = 5
)

// citationPattern 提取模型回答中的 [38]、[47] 等引用编号。
//
// 编号是知识片段在知识库里的固定数字 ID，不是会话内临时编号。
var citationPattern = regexp.MustCompile(`\[(\d{1,3})\]`)

// Citation 是一条来源引用。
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

// ToolCallSummary 是一次工具调用的摘要，交给调用方做展示或审计。
type ToolCallSummary struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

// Request 是一次对话请求。
type Request struct {
	// SessionID 是会话标识，同时也是会话历史的归属键。
	SessionID string `json:"session_id"`
	// StoreID 预留给门店级数据绑定，当前阶段暂不参与检索过滤。
	StoreID string `json:"store_id,omitempty"`
	// Message 是用户这一轮说的话。
	Message string `json:"message"`
}

// Result 是一轮对话的结果。
type Result struct {
	Answer    string            `json:"answer"`
	Citations []Citation        `json:"citations"`
	ToolCalls []ToolCallSummary `json:"tool_calls,omitempty"`
	Rounds    int               `json:"rounds"`
}

// Service 持有模型客户端、工具注册表和会话存储，负责跑完一轮对话。
type Service struct {
	client   *llm.Client
	registry *tool.Registry
	store    *session.Store
	toolDefs []tool.Definition
	system   llm.Message

	// mu 串行化同一进程内的会话读写。
	// 当前只有一个进程、会话量很小，先保证正确；后续按会话粒度细化成每会话一把锁。
	mu sync.Mutex
}

// NewService 装配对话服务。三个依赖都必须非空，缺一个都无法完成一轮对话。
func NewService(client *llm.Client, registry *tool.Registry, store *session.Store) (*Service, error) {
	if client == nil {
		return nil, fmt.Errorf("模型客户端不能为空")
	}
	if registry == nil {
		return nil, fmt.Errorf("工具注册表不能为空")
	}
	if store == nil {
		return nil, fmt.Errorf("会话存储不能为空")
	}

	return &Service{
		client:   client,
		registry: registry,
		store:    store,
		toolDefs: registry.Definitions(),
		system:   buildSystemMessage(),
	}, nil
}

// Chat 处理一轮对话：追加用户消息、跑模型循环、回填引用、落盘历史。
func (s *Service) Chat(ctx context.Context, req Request) (Result, error) {
	userID, err := session.NormalizeUserID(req.SessionID)
	if err != nil {
		return Result{}, fmt.Errorf("session_id 无效：%w", err)
	}
	message := strings.TrimSpace(req.Message)
	if message == "" {
		return Result{}, fmt.Errorf("message 不能为空")
	}
	if s == nil {
		return Result{}, fmt.Errorf("对话服务未初始化")
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	sess := s.store.Get(userID)
	sess.Append(llm.Message{Role: "user", Content: &message})

	result, runErr := s.run(ctx, sess)
	// 即使本轮失败也把已产生的历史落盘，下次还能看到这轮问到哪一步。
	if err := s.store.Save(sess); err != nil {
		if runErr != nil {
			return Result{}, fmt.Errorf("%w（会话落盘也失败：%v）", runErr, err)
		}
		return Result{}, fmt.Errorf("会话落盘失败：%w", err)
	}
	return result, runErr
}

// run 跑完一轮模型与工具的循环，直到模型给出最终回答。
func (s *Service) run(ctx context.Context, sess *session.Session) (Result, error) {
	toolRetries := make(map[string]int)
	trace := make([]ToolCallSummary, 0, 4)

	for round := 1; round <= MaxAgentRounds; round++ {
		// 历史按上限裁剪后再送出，避免上下文无限增长。
		requestMessages := append(
			[]llm.Message{s.system},
			sess.MessagesForModel(session.DefaultMaxMessages)...,
		)
		resp, err := s.client.Chat(ctx, llm.ChatRequest{
			Messages: requestMessages,
			Tools:    s.toolDefs,
		})
		if err != nil {
			return Result{}, err
		}

		// 没有工具调用，说明这一轮已经可以给最终回答。
		if len(resp.ToolCalls) == 0 {
			answer := strings.TrimSpace(resp.Content)
			if answer == "" {
				answer = "（模型没有返回文本内容）"
			}
			sess.Append(llm.Message{Role: "assistant", Content: &answer})

			// 引用来源从整个会话历史里回填：
			// 模型复用了历史中的检索结果时，来源依然能对上。
			return Result{
				Answer:    answer,
				Citations: buildCitations(answer, buildCitationIndex(sess)),
				ToolCalls: trace,
				Rounds:    round,
			}, nil
		}

		calls, err := s.executeToolCalls(ctx, sess, resp, toolRetries)
		trace = append(trace, calls...)
		if err != nil {
			return Result{}, err
		}
	}

	return Result{},
		fmt.Errorf("已达到最大 Agent 轮数 %d，仍未得到最终回答；请检查模型是否在反复调用同一工具", MaxAgentRounds)
}

// executeToolCalls 执行模型本轮返回的全部工具调用，并把结果写回历史。
func (s *Service) executeToolCalls(
	ctx context.Context,
	sess *session.Session,
	resp *llm.ChatResponse,
	toolRetries map[string]int,
) ([]ToolCallSummary, error) {
	// 先把 assistant 的 tool_calls 消息加入历史，后续 tool 消息必须按 id 与它配对。
	sess.Append(llm.Message{
		Role:      "assistant",
		ToolCalls: resp.ToolCalls,
		Reasoning: resp.Reasoning,
	})

	summaries := make([]ToolCallSummary, 0, len(resp.ToolCalls))
	for _, call := range resp.ToolCalls {
		summary := ToolCallSummary{
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		}

		executeResult, toolErr := s.registry.Execute(ctx, tool.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: json.RawMessage(call.Function.Arguments),
		})
		if toolErr != nil {
			summary.OK = false
			summary.Error = toolErr.Error()
			summaries = append(summaries, summary)
			if err := appendToolErrorOrRetry(ctx, sess, toolRetries, call.ID, call.Function.Name, toolErr); err != nil {
				return summaries, err
			}
			continue
		}

		summary.OK = true
		delete(toolRetries, call.Function.Name)
		summaries = append(summaries, summary)

		toolContent := executeResult.Content
		sess.Append(llm.Message{
			Role:       "tool",
			Name:       executeResult.ToolName,
			ToolCallID: executeResult.ToolCallID,
			Content:    &toolContent,
		})
	}
	return summaries, nil
}

// appendToolErrorOrRetry 把工具错误回传给模型，让模型据此修正参数或换方案。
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
	if toolRetries[toolName] >= MaxToolRetries {
		errorContent, marshalErr := tool.MarshalErrorMessage(toolName,
			fmt.Errorf("工具连续失败，已达到最大重试次数 %d；请停止重试并转人工或提示稍后再试：%w", MaxToolRetries, err))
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

// buildSystemMessage 构造每轮固定发送的系统提示。
//
// 它不携带任何检索内容：知识库检索已经改成模型可调用的工具，
// 查什么、查几次由模型自己决定。
func buildSystemMessage() llm.Message {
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
// 索引里查不到的编号直接丢弃，避免把模型幻觉出的编号当成有效来源。
func buildCitations(answer string, index map[int]Citation) []Citation {
	if strings.TrimSpace(answer) == "" {
		return []Citation{}
	}

	matches := citationPattern.FindAllStringSubmatch(answer, -1)

	seen := make(map[int]struct{}, len(matches))
	citations := make([]Citation, 0, len(matches))

	for _, match := range matches {
		number, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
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

	// 按引用编号稳定排序，保证返回顺序固定。
	sort.SliceStable(citations, func(i, j int) bool {
		return citations[i].Index < citations[j].Index
	})
	return citations
}

// BuildCitations 对外暴露回填能力，方便调用方在需要时单独复用。
func BuildCitations(answer string, sess *session.Session) []Citation {
	return buildCitations(answer, buildCitationIndex(sess))
}
