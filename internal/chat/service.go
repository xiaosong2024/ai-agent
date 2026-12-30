// Package chat 封装 Agent 的一轮完整对话能力。
//
// 这里承担三件事：跑模型与工具的循环、把回答里的引用编号回填成真实来源、把会话历史落盘。
// 命令行（cmd/agent）和 HTTP 接口（internal/api）都只是它的外壳，换一种接入方式不需要改业务逻辑。
package chat

import (
	// context 用于把超时和取消信号贯穿到每一次模型调用和工具执行。
	"context"
	// encoding/json 用来序列化工具入参、反序列化知识库工具返回的片段数组。
	"encoding/json"
	// fmt 用于组装错误信息，把底层原因包进可读的上下文里。
	"fmt"
	// regexp 用来从模型回答里提取 [38] 这种引用标记。
	"regexp"
	// sort 用于把引用按编号排序，保证输出顺序稳定。
	"sort"
	// strconv 把正则捕获到的编号字符串转成整数。
	"strconv"
	// strings 负责清理用户输入和历史内容的空白。
	"strings"
	// sync 提供互斥锁，串行化同一进程内的会话读写。
	"sync"

	// llm 提供消息、请求、响应这些模型层的数据结构。
	"ai-agent/internal/llm"
	// session 提供会话历史的内存结构和落盘能力。
	"ai-agent/internal/session"
	// tool 提供工具调用与注册表的抽象。
	"ai-agent/internal/tool"
	// tools 里有知识库工具的具体定义，回填引用时要认它的工具名和返回结构。
	"ai-agent/internal/tool/tools"
)

const (
	// MaxAgentRounds 限制一轮对话最多调用模型的次数。
	// 模型如果一直返回 tool_calls，没有这个上限就是死循环，每次调用都在烧钱。
	MaxAgentRounds = 10

	// MaxToolRetries 限制同一个工具连续失败后的修正次数。
	// 达到上限就把“别试了，转人工”写进工具结果，让模型停止重试。
	MaxToolRetries = 5
)

// citationPattern 用于提取模型回答里的引用编号，例如 [38]、[47]。
//
// 限定 1 到 3 位数字：知识库当前只有一百多个片段，三位足够；
// 放宽会把“[2024]”这种年份误认成引用编号。
// 编号是片段在知识库里的固定数字 ID，跟会话无关，所以不需要在会话里另外发号。
var citationPattern = regexp.MustCompile(`\[(\d{1,3})\]`)

// Citation 是一条来源引用，对应模型回答里出现的一个编号。
//
// 当前阶段只做“编号 → 检索结果元数据”的映射；
// 不校验引用位置的内容是否真的支持那句回答，那属于后续的答案可信度评估。
type Citation struct {
	// Index 是片段在知识库里的固定数字 ID，也是回答里方括号中的那个数字。
	Index int `json:"index"`
	// ChunkID 是切块时的稳定字符串标识，用于和原始文档对齐，不对外当编号用。
	ChunkID string `json:"chunk_id"`
	// SourceFile 是片段所属文件的相对路径，前端展示来源时最直观的信息。
	SourceFile string `json:"source_file"`
	// SourceTitle 是文档标题，可能为空，所以标了 omitempty。
	SourceTitle string `json:"source_title,omitempty"`
	// Section 是片段所在的小节标题，为空时前端自己兜底。
	Section string `json:"section,omitempty"`
	// Score 是检索时的向量相似度，只作为辅助信息，不代表引用一定准确。
	Score float64 `json:"score"`
}

// ToolCallSummary 是一次工具调用的摘要，交给调用方做展示、审计或排障。
//
// 它不包含工具返回的完整内容：那可能很长，放在历史里就够了，摘要只留“谁被调、参数是什么、成没成”。
type ToolCallSummary struct {
	// Name 是工具名，例如 searchKnowledgeBase。
	Name string `json:"name"`
	// Arguments 是模型生成的原始 JSON 参数字符串，原样保留便于复现问题。
	Arguments string `json:"arguments"`
	// OK 表示这次调用是否成功。
	OK bool `json:"ok"`
	// Error 只在失败时出现，保存工具返回的错误描述。
	Error string `json:"error,omitempty"`
}

// Request 是一次对话请求。
type Request struct {
	// SessionID 既标识会话，也是会话历史的归属键。
	// 当前最简版本一个用户只有一个会话，所以它就等于用户标识。
	SessionID string `json:"session_id"`
	// Message 是用户这一轮说的话。
	Message string `json:"message"`
}

// Result 是一轮对话的结果，直接作为 HTTP 响应返回。
type Result struct {
	// Answer 是模型的最终回答文本，里面保留 [38] 这类引用标记。
	Answer string `json:"answer"`
	// Citations 是回填好的来源列表，按编号升序排列。
	Citations []Citation `json:"citations"`
	// ToolCalls 是本轮所有工具调用的摘要，按执行顺序排列。
	ToolCalls []ToolCallSummary `json:"tool_calls,omitempty"`
	// Rounds 是本轮实际调用模型的次数，用来观察模型是否在反复绕圈。
	Rounds int `json:"rounds"`
}

// Service 持有模型客户端、工具注册表和会话存储，负责跑完一轮对话。
//
// 它是无状态的（除了那把锁）：真正的会话数据在 store 里，所以同一个进程可以服务多个用户。
type Service struct {
	// client 是对话模型客户端，每次调用发一次 HTTP 请求。
	client *llm.Client
	// registry 按名字分发工具调用，是模型与本地能力之间的唯一通道。
	registry *tool.Registry
	// store 管理会话历史，负责从文件加载和回写。
	store *session.Store
	// toolDefs 是启动时算好并缓存的工具定义，每轮请求都要带上，没必要重复构造。
	toolDefs []tool.Definition
	// system 是每轮固定发送的系统提示，同样在启动时构造一次。
	system llm.Message

	// mu 串行化同一进程内的会话读写。
	// 当前只有一个进程、会话量很小，先保证正确；后续按会话粒度细化成每会话一把锁，
	// 否则两个用户同时聊天会互相排队。
	mu sync.Mutex
}

// NewService 装配对话服务。三个依赖都必须非空，缺一个都无法完成一轮对话。
func NewService(client *llm.Client, registry *tool.Registry, store *session.Store) (*Service, error) {
	// 模型客户端缺失就没法生成回答，这里直接拒绝，避免空指针留到运行时。
	if client == nil {
		return nil, fmt.Errorf("模型客户端不能为空")
	}
	// 注册表缺失意味着模型即使要求调用工具也没人执行，属于装配错误。
	if registry == nil {
		return nil, fmt.Errorf("工具注册表不能为空")
	}
	// 存储缺失会导致多轮对话和引用回填全部失效，同样必须在启动阶段暴露。
	if store == nil {
		return nil, fmt.Errorf("会话存储不能为空")
	}

	// 工具定义和系统提示都在这里构造一次并缓存：
	// 它们只依赖注册表和常量，每轮重新生成纯属浪费。
	return &Service{
		client:   client,
		registry: registry,
		store:    store,
		toolDefs: registry.Definitions(),
		system:   buildSystemMessage(),
	}, nil
}

// Chat 处理一轮对话：校验入参、追加用户消息、跑模型循环、回填引用、落盘历史。
//
// 这是整个包唯一的对外方法，所有调用方都从这里进来。
func (s *Service) Chat(ctx context.Context, req Request) (Result, error) {
	// 先校验会话标识。它同时是落盘时的目录键，必须能安全地当成文件名使用，
	// 所以统一走 NormalizeUserID 做规范化，非法字符在这一步就被挡掉。
	userID, err := session.NormalizeUserID(req.SessionID)
	if err != nil {
		return Result{}, fmt.Errorf("session_id 无效：%w", err)
	}
	// 去掉首尾空白再判断是否为空：只输入空格和回车不算有效提问，不该消耗模型调用。
	message := strings.TrimSpace(req.Message)
	if message == "" {
		return Result{}, fmt.Errorf("message 不能为空")
	}
	// 防御性检查：方法在 nil 接收者上被调用时给出明确提示，而不是在后续字段访问时崩掉。
	if s == nil {
		return Result{}, fmt.Errorf("对话服务未初始化")
	}

	// 加锁保护整个会话读写过程。
	// 锁的范围覆盖“读历史 → 调模型 → 写历史 → 落盘”，因为这几步用的是同一个会话对象，
	// 中途插入另一轮对话会让历史交错、引用编号错位。
	s.mu.Lock()
	defer s.mu.Unlock()

	// 取出会话。不存在时会新建一个空会话，第一次对话就是这么诞生的。
	sess := s.store.Get(userID)
	// 先把用户这句话写进历史，模型下一轮才能看到完整上下文。
	// 注意这里写的是清理过空白的文本，保证历史里不会有纯空白的用户消息。
	sess.Append(llm.Message{Role: "user", Content: &message})

	// 跑模型与工具的循环。失败也可能已经产生半截历史（比如查完工具但模型超时），
	// 所以要先把 result 和 error 分开接住，落盘之后再决定返回什么。
	result, runErr := s.run(ctx, sess)
	// 即使本轮失败也把已产生的历史落盘，下次还能看到这轮问到哪一步。
	if err := s.store.Save(sess); err != nil {
		// 落盘失败和本轮失败同时发生时，两条信息都要带上，否则排查时会误以为只有一个问题。
		if runErr != nil {
			return Result{}, fmt.Errorf("%w（会话落盘也失败：%v）", runErr, err)
		}
		// 只有落盘失败：回答其实已经生成，但历史没保住，仍然按失败返回，
		// 因为下一轮对话会看到缺失的上下文，行为不可预期。
		return Result{}, fmt.Errorf("会话落盘失败：%w", err)
	}
	// 落盘成功时按原样返回本轮结果或原错误。
	return result, runErr
}

// run 跑完一轮模型与工具的循环，直到模型给出最终回答。
//
// 每轮的结构是固定的：发请求 → 看有没有 tool_calls → 没有就收口，有就执行后继续。
func (s *Service) run(ctx context.Context, sess *session.Session) (Result, error) {
	// 记录每个工具连续失败的次数。
	// 按工具名而不是按原始参数统计，因为模型修正参数后会生成新的 tool_call_id，
	// 用参数指纹统计会把“同一个工具反复失败”误判成不同问题。
	toolRetries := make(map[string]int)
	// 收集本轮所有工具调用的摘要，最终放进结果里返回给调用方。
	trace := make([]ToolCallSummary, 0, 4)

	// 最多跑 MaxAgentRounds 轮，防止模型陷入“反复调工具”的死循环。
	for round := 1; round <= MaxAgentRounds; round++ {
		// 组装本次请求的消息列表：固定的系统提示放在最前面，后面才是历史。
		// 历史按消息条数上限裁剪，避免长会话把上下文撑爆、把成本推高。
		requestMessages := append(
			[]llm.Message{s.system},
			sess.MessagesForModel(session.DefaultMaxMessages)...,
		)
		// 真正发出请求。这里会阻塞，直到模型返回或超时/取消。
		resp, err := s.client.Chat(ctx, llm.ChatRequest{
			Messages: requestMessages,
			Tools:    s.toolDefs,
		})
		// 网络错误、超时、模型报错都在这里统一返回，交给 Chat 去落盘和包装。
		if err != nil {
			return Result{}, err
		}

		// 没有工具调用，说明模型认为信息已经够了，可以给最终回答。
		if len(resp.ToolCalls) == 0 {
			// 清理回答两端空白。模型偶尔会返回全空白内容，这时给一句兜底提示，
			// 避免前端拿到空字符串不知道发生了什么。
			answer := strings.TrimSpace(resp.Content)
			if answer == "" {
				answer = "（模型没有返回文本内容）"
			}
			// 把最终回答写进历史，下一轮用户追问时模型能看到自己说过什么。
			sess.Append(llm.Message{Role: "assistant", Content: &answer})

			// 引用来源从整个会话历史里回填，而不是只看本轮检索：
			// 模型复用了历史中的检索结果时，来源依然能对上。
			// 这就是“查过的资料要记住、下次不用重查”的实现方式。
			return Result{
				Answer:    answer,
				Citations: buildCitations(answer, buildCitationIndex(sess)),
				ToolCalls: trace,
				Rounds:    round,
			}, nil
		}

		// 有工具调用：逐个执行，把结果写回历史，然后进入下一轮让模型继续推理。
		calls, err := s.executeToolCalls(ctx, sess, resp, toolRetries)
		// 即使执行中途出错，也要把已经收集到的摘要带上，方便定位是在哪个工具上出的问题。
		trace = append(trace, calls...)
		if err != nil {
			return Result{}, err
		}
	}

	// 跑满上限还没有最终回答，说明模型行为异常，把轮数告诉调用方便于排查。
	return Result{},
		fmt.Errorf("已达到最大 Agent 轮数 %d，仍未得到最终回答；请检查模型是否在反复调用同一工具", MaxAgentRounds)
}

// executeToolCalls 执行模型本轮返回的全部工具调用，并把结果写回历史。
//
// 返回的摘要是给调用方看的，写进历史的消息才是给模型看的，两者内容不同但来源一致。
func (s *Service) executeToolCalls(
	ctx context.Context,
	sess *session.Session,
	resp *llm.ChatResponse,
	toolRetries map[string]int,
) ([]ToolCallSummary, error) {
	// 先把 assistant 的 tool_calls 消息加入历史。
	// 这一步顺序很关键：后续每条 tool 消息都必须通过 tool_call_id 与它配对，
	// 少了这条消息，模型会认为工具结果是凭空出现的，接口也会拒绝这样的消息序列。
	sess.Append(llm.Message{
		Role:      "assistant",
		ToolCalls: resp.ToolCalls,
		// 有些模型会返回推理过程，原样保存，保持消息结构完整。
		Reasoning: resp.Reasoning,
	})

	// 预分配摘要切片，容量按本轮调用个数给，避免反复扩容。
	summaries := make([]ToolCallSummary, 0, len(resp.ToolCalls))
	for _, call := range resp.ToolCalls {
		// 先记下工具名和原始参数，无论成败都要留在摘要里。
		summary := ToolCallSummary{
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		}

		// 交给注册表执行。注册表负责按名字找工具、把 JSON 反序列化成强类型入参，
		// 并把工具内部的 panic 兜成 error，所以这里只需要分成功和失败两种处理。
		executeResult, toolErr := s.registry.Execute(ctx, tool.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: json.RawMessage(call.Function.Arguments),
		})
		// 失败分支：记录错误、把错误回传给模型、继续处理下一个调用。
		if toolErr != nil {
			summary.OK = false
			summary.Error = toolErr.Error()
			summaries = append(summaries, summary)
			// 错误要以 tool 消息的形式写进历史，模型才知道这次失败并尝试修正参数。
			if err := appendToolErrorOrRetry(ctx, sess, toolRetries, call.ID, call.Function.Name, toolErr); err != nil {
				return summaries, err
			}
			continue
		}

		// 成功分支：标记成功，并清掉这个工具的连续失败计数。
		// 清零是必须的，否则历史上失败过几次的工具有一次成功之后，
		// 下次偶发失败会直接跳过重试机会。
		summary.OK = true
		delete(toolRetries, call.Function.Name)
		summaries = append(summaries, summary)

		// 把工具返回的内容作为 tool 消息写进历史。
		// 知识库检索结果也在这里落库，最终回答的引用回填就是靠扫这些消息。
		toolContent := executeResult.Content
		sess.Append(llm.Message{
			Role: "tool",
			// 工具名和调用 ID 都要带，前者用于回填引用时识别知识库工具，后者用于配对。
			Name:       executeResult.ToolName,
			ToolCallID: executeResult.ToolCallID,
			Content:    &toolContent,
		})
	}
	// 全部执行完，把摘要交回去。
	return summaries, nil
}

// appendToolErrorOrRetry 把工具错误回传给模型，让模型据此修正参数或换方案。
//
// 连续失败到达上限时，错误文案会明确要求停止重试，避免模型在同一处反复撞墙。
func appendToolErrorOrRetry(
	ctx context.Context,
	sess *session.Session,
	toolRetries map[string]int,
	toolCallID string,
	toolName string,
	err error,
) error {
	// 上下文已经取消（客户端断开或整体超时）时直接返回，不再往历史里追加内容。
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// 已经达到重试上限：写一条更强的错误消息，明确要求模型停止重试。
	if toolRetries[toolName] >= MaxToolRetries {
		errorContent, marshalErr := tool.MarshalErrorMessage(toolName,
			fmt.Errorf("工具连续失败，已达到最大重试次数 %d；请停止重试并转人工或提示稍后再试：%w", MaxToolRetries, err))
		// 连错误消息都序列化失败，说明参数本身有问题，直接把错误抛出去，不再继续。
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

	// 未达到上限：累加失败次数，然后把原始错误回传给模型，给它一次改正的机会。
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
// 查什么、查几次由模型自己决定。这也是“像一个有判断力的客服”而不是“每次都机械查一遍”的关键。
func buildSystemMessage() llm.Message {
	// 用 Builder 逐段拼接，比多次字符串相加少几次内存分配。
	var builder strings.Builder
	// 第一句交代身份和职责范围，让模型知道自己只负责售后政策和办理流程。
	builder.WriteString("你是肯德基门店客服助手，负责解答售后政策与办理业务流程。\n")
	builder.WriteString("可用能力：\n")
	// 知识库工具的使用条件写得很明确：涉及政策、时效、金额、流程这类稳定事实必须先查，
	// 同时允许模型在“本次对话已查过且话题未变”时不重复查，避免多轮里反复检索同一批资料。
	builder.WriteString("1. searchKnowledgeBase：企业知识库，提供政策、时效、金额规则、办理流程等稳定事实。凡涉及这类事实，必须先调用该工具检索，不得凭印象作答；本次对话已查过且话题未变的，不要重复检索。\n")
	// 订单与退款工具提供实时数据，和知识库的“规则”是两种信息，不能互相替代。
	builder.WriteString("2. 订单与退款工具：订单状态、金额、退款单号等实时业务数据，一律以工具返回为准。\n")
	builder.WriteString("使用规则：\n")
	// 明确两者的分工：知识库讲规则，工具讲事实，避免模型拿旧规则去覆盖实时状态。
	builder.WriteString("1. 知识库只提供规则、流程和背景信息，不能替代订单查询、退款申请等工具结果。\n")
	// 冲突时的处理方式要写死，否则模型会自由发挥，编出一个不存在的结论。
	builder.WriteString("2. 如果知识库与工具结果冲突，不要自行编造；应说明冲突点，并优先使用工具返回的实时数据。\n")
	// 内部字段不该出现在客服话术里，这条抑制了模型把调试信息吐给用户的倾向。
	builder.WriteString("3. 不要输出 chunk_id、向量相似度或原始 JSON，除非用户明确要求调试信息。\n")
	// 引用规则是本项目的核心约束：编号必须照抄片段正文开头的那个数字。
	// 之前出现过模型按“第几条结果”自己从 1 数的问题，所以这里强调它不是顺序号。
	builder.WriteString("4. 回答中引用知识库事实时，必须照抄该片段正文开头的编号，例如片段正文以 [47] 开头就写 [47]。这个编号是片段在知识库里的固定 ID，不是从 1 开始的顺序号，禁止按结果顺序自己重新编号。\n")
	// 只允许引用真实出现过的编号，配合回填阶段的过滤，两头一起挡幻觉编号。
	builder.WriteString("5. 只能使用检索结果里真实出现过的编号；不要编造不存在的引用编号。\n")
	// 允许说“不知道”。宁可承认查不到，也不要猜一个看似合理的答案。
	builder.WriteString("6. 如果知识库没有足够信息，直接说明无法确认，不要猜测。\n")
	content := builder.String()
	// 包装成标准消息结构，角色固定是 system。
	return llm.Message{
		Role:    "system",
		Content: &content,
	}
}

// buildCitationIndex 从会话历史里汇总知识库检索结果，建立“编号 → 来源”的映射。
//
// 编号是片段在知识库里的固定数字 ID，跟会话无关：同一条片段永远是同一个号，
// 不同批次的检索不会撞号，模型跨轮复用旧结论时引用的号依然能对上来源。
// 仍然按出现顺序覆盖，只为兜住历史里可能出现的异常数据，正常情况不会触发。
func buildCitationIndex(sess *session.Session) map[int]Citation {
	// 用 map 而不是切片，因为模型引用编号是随机的，需要按编号直接查到来源。
	index := make(map[int]Citation)
	// 会话为空时返回空 map，调用方不必做 nil 判断。
	if sess == nil {
		return index
	}

	// 逐条扫描历史消息，只挑出知识库工具的返回。
	for _, msg := range sess.Messages {
		// 两个条件都要满足：角色是 tool（工具结果），且工具名是知识库检索。
		// 其他工具的返回里没有片段结构，混进来只会浪费解析。
		if msg.Role != "tool" || msg.Name != tools.KnowledgeToolName {
			continue
		}
		// 取出消息正文。历史里可能存在没有正文的空消息，跳过即可。
		content := msg.MessageContent()
		if strings.TrimSpace(content) == "" {
			continue
		}

		// 工具结果本身就是序列化后的片段数组，直接解析即可。
		// 解析失败说明这条消息不是本版本写进去的（比如旧格式），静默跳过，
		// 因为引用回填属于增强能力，不能因为一条脏数据就整轮失败。
		var chunks []tools.KnowledgeChunk
		if err := json.Unmarshal([]byte(content), &chunks); err != nil {
			continue
		}
		// 把每条片段登记进索引：键是数字 ID，值是回填来源所需的全部元数据。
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
	// 空回答不需要引用，返回空切片而不是 nil，保证 JSON 里是 [] 而不是 null。
	if strings.TrimSpace(answer) == "" {
		return []Citation{}
	}

	// 一次性抓出回答里所有形如 [38] 的标记。
	matches := citationPattern.FindAllStringSubmatch(answer, -1)

	// 用集合去重：同一个编号在回答里出现多次，只保留一条来源。
	seen := make(map[int]struct{}, len(matches))
	citations := make([]Citation, 0, len(matches))

	for _, match := range matches {
		// 正则第一个捕获组就是编号数字，转成整数后才能查索引。
		number, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		// 索引里没有这个编号，说明模型编了一个，直接忽略。
		// 这一步是引用可信度的最低保障：没有来源支撑的编号不会出现在结果里。
		citation, ok := index[number]
		if !ok {
			continue
		}
		// 已经收录过同一个编号就跳过。
		if _, exists := seen[number]; exists {
			continue
		}
		seen[number] = struct{}{}
		citations = append(citations, citation)
	}

	// 按引用编号稳定排序，保证同一段回答多次返回时顺序一致。
	// 用 Stable 而不是普通排序，是为了在编号相同（理论上不会）时不打乱原始顺序。
	sort.SliceStable(citations, func(i, j int) bool {
		return citations[i].Index < citations[j].Index
	})
	return citations
}

// BuildCitations 对外暴露回填能力，方便调用方在需要时单独复用。
//
// 例如维护命令想检查“某段回答能对上哪些来源”，不需要构造 Service，直接调这个函数即可。
func BuildCitations(answer string, sess *session.Session) []Citation {
	return buildCitations(answer, buildCitationIndex(sess))
}
