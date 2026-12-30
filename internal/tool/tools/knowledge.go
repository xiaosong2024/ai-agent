package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ai-agent/internal/rag"
	"ai-agent/internal/tool"
)

// 知识库工具的检索预算。
//
// 第一版把"查多少、给模型看多少"固定成常量，先看召回和体量，
// 之后做成配置项再谈调参。
const (
	// knowledgeDefaultTopK 是默认返回的片段数。
	knowledgeDefaultTopK = 3
	// knowledgeMaxTopK 是单次检索允许的片段上限。
	knowledgeMaxTopK = 5
	// knowledgeMaxContentChars 限制单条片段送给模型的正文字数，避免一次检索吃满上下文。
	knowledgeMaxContentChars = 500
)

// SearchKnowledgeParams 是 searchKnowledgeBase 工具参数。
type SearchKnowledgeParams struct {
	Query string `json:"query"`
	TopK  int    `json:"top_k"`
}

// KnowledgeChunk 是一条送给模型的知识片段。
//
// ID 是片段在知识库里的固定序号，也是模型唯一要引用的东西：
// 正文前面直接带上 [ID]，模型总结时连同句子一起抄，回填按同一个 ID 找回来源。
type KnowledgeChunk struct {
	ID          int     `json:"id"`
	ChunkID     string  `json:"chunk_id"`
	SourceFile  string  `json:"source_file"`
	SourceTitle string  `json:"source_title,omitempty"`
	Section     string  `json:"section,omitempty"`
	Score       float64 `json:"score"`
	Content     string  `json:"content"`
}

// SearchKnowledgeTool 检索企业知识库。
type SearchKnowledgeTool struct {
	retriever *rag.Retriever
}

// NewSearchKnowledgeTool 创建知识库检索工具。
func NewSearchKnowledgeTool(retriever *rag.Retriever) *SearchKnowledgeTool {
	return &SearchKnowledgeTool{retriever: retriever}
}

// KnowledgeToolName 是知识库检索工具的名称。
// 主流程回填引用来源时也要用它从会话历史里认出检索结果。
const KnowledgeToolName = "searchKnowledgeBase"

func (t *SearchKnowledgeTool) Name() string { return KnowledgeToolName }

func (t *SearchKnowledgeTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name: t.Name(),
		Description: "检索企业知识库，返回与问题最相关的政策、规则、流程片段。" +
			"只要回答需要依赖售后政策、时效、金额规则、办理流程、费用标准这类稳定事实，就必须先调用本工具，不得凭印象作答。" +
			"本次对话里已经查过、话题没有变化的，不要重复检索。" +
			"返回的每条片段都带 id，并且正文开头已经写好 [id] 形式的引用标记；" +
			"回答时直接照抄这个编号，它是片段在知识库里的固定编号，不是从 1 开始的顺序号，不要自己重新计数。" +
			"实时业务数据（订单状态、退款单状态）不属于知识库，请改用业务工具。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				"query": {Type: "string", Description: "检索用的自然语言问题或关键词，越具体越好。"},
				"top_k": {Type: "integer", Description: "返回片段数量，默认 3，最多 5。"},
			},
			Required: []string{"query"},
		},
	}
}

func (t *SearchKnowledgeTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	params, err := tool.ParseArguments[SearchKnowledgeParams](args)
	if err != nil {
		return nil, err
	}
	query := strings.TrimSpace(params.Query)
	if query == "" {
		return nil, fmt.Errorf("searchKnowledgeBase 参数校验失败：query 不能为空")
	}
	if t.retriever == nil {
		return nil, fmt.Errorf("知识库未启用，无法检索")
	}

	topK := params.TopK
	if topK <= 0 {
		topK = knowledgeDefaultTopK
	}
	if topK > knowledgeMaxTopK {
		topK = knowledgeMaxTopK
	}

	results, err := t.retriever.Search(ctx, query, topK)
	if err != nil {
		return nil, err
	}

	chunks := make([]KnowledgeChunk, 0, len(results))
	for _, item := range results {
		body := truncateKnowledgeContent(item.Content)
		chunks = append(chunks, KnowledgeChunk{
			ID:          item.ChunkNo,
			ChunkID:     item.ChunkID,
			SourceFile:  item.SourceFile,
			SourceTitle: item.SourceTitle,
			Section:     item.Section,
			Score:       item.Score,
			// 编号直接写进正文：模型总结时是连着句子抄的，
			// 比让它去读 id 字段可靠得多。
			Content: fmt.Sprintf("[%d] %s", item.ChunkNo, body),
		})
	}
	return chunks, nil
}

// truncateKnowledgeContent 按字符数截断片段正文，保留可读的截断标记。
func truncateKnowledgeContent(content string) string {
	content = strings.TrimSpace(content)
	runes := []rune(content)
	if len(runes) <= knowledgeMaxContentChars {
		return content
	}
	return string(runes[:knowledgeMaxContentChars]) + "……（原文过长，已截断）"
}
