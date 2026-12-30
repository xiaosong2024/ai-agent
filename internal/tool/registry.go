package tool

import (
	// context 传递给具体工具，让工具执行能响应取消和超时。
	"context"
	// encoding/json 解析工具参数，并把结果序列化。
	"encoding/json"
	// fmt 用于构造可读的错误信息。
	"fmt"
)

// Registry 保存工具名称到工具实现的映射。
//
// 它是模型与本地能力之间的唯一通道：模型只给出工具名和 JSON 参数，
// 由注册表负责找到实现、执行、把结果序列化回统一格式。
// 有它之后，新增工具只需要注册，不用改模型循环的代码。
type Registry struct {
	// tools 的键是工具名，值是实现。用 map 保证按名字查找是常数时间。
	tools map[string]Tool
}

// NewRegistry 创建空工具注册表。
// map 必须在这里初始化，否则后续 Register 往 nil map 里写会 panic。
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// Register 注册一个工具。重复名称会覆盖旧实现，便于测试替换。
//
// 覆盖而不是报错，是为了测试时能用假实现替换真实工具，
// 生产环境里工具名冲突属于人为失误，靠代码评审保证。
func (r *Registry) Register(t Tool) error {
	// 空注册表无法注册，直接拒绝。
	if r == nil {
		return fmt.Errorf("工具注册表为空")
	}
	// 空工具没有任何行为，注册进来只会在调用时 panic。
	if t == nil {
		return fmt.Errorf("不能注册空工具")
	}
	// 名字是分发的唯一依据，为空就无法被模型指定。
	name := t.Name()
	if name == "" {
		return fmt.Errorf("工具名称不能为空")
	}
	// 直接写入，同名会覆盖。
	r.tools[name] = t
	return nil
}

// Get 按名称获取工具。
//
// 返回两个值而不是一个，是为了让调用方能区分“工具不存在”和“工具存在但返回 nil”，
// 前者是模型幻觉，后者是代码错误，处理方式完全不同。
func (r *Registry) Get(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	t, ok := r.tools[name]
	return t, ok
}

// Definitions 返回全部工具的模型定义。
//
// 每次调用模型的请求都要带上它，所以这个切片在 Service 构造时算好并缓存，
// 避免每轮重复遍历和构造。
func (r *Registry) Definitions() []Definition {
	if r == nil {
		return nil
	}
	// 预分配容量，数量就是注册的工具数。
	result := make([]Definition, 0, len(r.tools))
	for _, t := range r.tools {
		// 外层 Type 固定为 function，内层是工具自己声明的 schema。
		result = append(result, Definition{
			Type:     "function",
			Function: t.Schema(),
		})
	}
	return result
}

// Execute 执行一次工具调用，并统一处理 panic 和结果序列化。
//
// 这是唯一会被模型循环调用的入口，所以把三件容易出错的事集中在这里做：
// 处理 nil、兜住 panic、序列化结果。
func (r *Registry) Execute(ctx context.Context, call ToolCall) (result ExecuteResult, err error) {
	// 空注册表无法执行任何工具。
	if r == nil {
		return ExecuteResult{}, fmt.Errorf("工具注册表为空")
	}

	// panic 兜底：具体工具里的空指针、越界等运行时会 panic，
	// 这里把它转成普通错误，让这一轮对话失败而不是整个进程崩溃。
	// 用 defer 是因为 panic 发生时正常返回路径不会执行。
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("工具执行发生 panic：%v", recovered)
		}
	}()

	// 按名字找工具实现。找不到说明模型编了个不存在的工具名，属于常见的幻觉。
	t, ok := r.Get(call.Name)
	if !ok {
		return ExecuteResult{}, fmt.Errorf("未知工具：%s", call.Name)
	}

	// 真正执行。具体工具自己负责反序列化参数、校验、调业务服务。
	value, err := t.Execute(ctx, call.Arguments)
	// 执行失败时仍带上调用 ID 和工具名，方便上层写回历史时配对。
	if err != nil {
		return ExecuteResult{ToolCallID: call.ID, ToolName: call.Name}, err
	}

	// 把任意返回值统一序列化成 JSON 字符串。
	content, err := MarshalResult(value)
	// 序列化失败说明工具返回值本身不可表示，同样是代码问题。
	if err != nil {
		return ExecuteResult{ToolCallID: call.ID, ToolName: call.Name}, err
	}
	// 成功路径返回完整结果，字段齐全，可以直接写进 tool 消息。
	return ExecuteResult{
		ToolCallID: call.ID,
		ToolName:   call.Name,
		Content:    content,
	}, nil
}

// ParseArguments 是工具实现共用的 JSON 参数解析辅助函数。
//
// 用泛型是为了让每个工具都能拿到强类型的参数结构，
// 而不用各自重复写一遍 Unmarshal 加错误包装。
func ParseArguments[T any](arguments json.RawMessage) (T, error) {
	// 声明零值，Unmarshal 直接往里填。
	var params T
	// 参数缺失、类型不符都会在这里失败，错误会被包装成 tool 消息回给模型，
	// 模型看到具体原因后通常会修正参数重试。
	if err := json.Unmarshal(arguments, &params); err != nil {
		return params, fmt.Errorf("解析工具参数失败：%w", err)
	}
	return params, nil
}
