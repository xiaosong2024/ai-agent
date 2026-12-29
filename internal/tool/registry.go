package tool

import (
	"context"
	"encoding/json"
	"fmt"
)

// Registry 保存工具名称到工具实现的映射。
type Registry struct {
	tools map[string]Tool
}

// NewRegistry 创建空工具注册表。
func NewRegistry() *Registry {
	return &Registry{tools: make(map[string]Tool)}
}

// Register 注册一个工具。重复名称会覆盖旧实现，便于测试替换。
func (r *Registry) Register(t Tool) error {
	if r == nil {
		return fmt.Errorf("工具注册表为空")
	}
	if t == nil {
		return fmt.Errorf("不能注册空工具")
	}
	name := t.Name()
	if name == "" {
		return fmt.Errorf("工具名称不能为空")
	}
	r.tools[name] = t
	return nil
}

// Get 按名称获取工具。
func (r *Registry) Get(name string) (Tool, bool) {
	if r == nil {
		return nil, false
	}
	t, ok := r.tools[name]
	return t, ok
}

// Definitions 返回全部工具的模型定义。
func (r *Registry) Definitions() []Definition {
	if r == nil {
		return nil
	}
	result := make([]Definition, 0, len(r.tools))
	for _, t := range r.tools {
		result = append(result, Definition{
			Type:     "function",
			Function: t.Schema(),
		})
	}
	return result
}

// Execute 执行一次工具调用，并统一处理 panic 和结果序列化。
func (r *Registry) Execute(ctx context.Context, call ToolCall) (result ExecuteResult, err error) {
	if r == nil {
		return ExecuteResult{}, fmt.Errorf("工具注册表为空")
	}

	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("工具执行发生 panic：%v", recovered)
		}
	}()

	t, ok := r.Get(call.Name)
	if !ok {
		return ExecuteResult{}, fmt.Errorf("未知工具：%s", call.Name)
	}

	value, err := t.Execute(ctx, call.Arguments)
	if err != nil {
		return ExecuteResult{ToolCallID: call.ID, ToolName: call.Name}, err
	}

	content, err := MarshalResult(value)
	if err != nil {
		return ExecuteResult{ToolCallID: call.ID, ToolName: call.Name}, err
	}
	return ExecuteResult{
		ToolCallID: call.ID,
		ToolName:   call.Name,
		Content:    content,
		Data:       value,
	}, nil
}

// ParseArguments 是工具实现共用的 JSON 参数解析辅助函数。
func ParseArguments[T any](arguments json.RawMessage) (T, error) {
	var params T
	if err := json.Unmarshal(arguments, &params); err != nil {
		return params, fmt.Errorf("解析工具参数失败：%w", err)
	}
	return params, nil
}
