package tools

import (
	// context 让检索请求能响应超时和取消。
	"context"
	// encoding/json 接收模型生成的原始参数。
	"encoding/json"
	// fmt 用于构造参数错误，以及把编号拼进片段正文。
	"fmt"
	// strings 用于清理查询词、截断正文。
	"strings"

	// rag 提供检索器和检索结果结构。
	"ai-agent/internal/rag"
	// tool 提供工具接口与参数解析辅助。
	"ai-agent/internal/tool"
)

// 知识库工具的检索预算。
//
// 第一版把"查多少、给模型看多少"固定成常量，先看召回和体量，
// 之后做成配置项再谈调参。
const (
	// knowledgeDefaultTopK 是默认返回的片段数。
	// 3 条足够覆盖大部分单一问题，再多会把上下文挤满、也会降低模型抓重点的能力。
	knowledgeDefaultTopK = 3
	// knowledgeMaxTopK 是单次检索允许的片段上限。
	// 上限存在的原因是防止模型传一个很大的值，导致上下文爆掉、成本失控。
	knowledgeMaxTopK = 5
	// knowledgeMaxContentChars 限制单条片段送给模型的正文字数，避免一次检索吃满上下文。
	// 按字符数而不是字节数算，保证中文不会被截在半截字上。
	knowledgeMaxContentChars = 500
)

// SearchKnowledgeParams 是 searchKnowledgeBase 工具参数。
type SearchKnowledgeParams struct {
	// Query 是检索用的自然语言问题或关键词，必填。
	Query string `json:"query"`
	// TopK 是希望返回的片段数，可为空，空时用默认值。
	TopK int `json:"top_k"`
}

// KnowledgeChunk 是一条送给模型的知识片段。
//
// ID 是片段在知识库里的固定序号，也是模型唯一要引用的东西：
// 正文前面直接带上 [ID]，模型总结时连同句子一起抄，回填按同一个 ID 找回来源。
// 这套设计解决了“模型按结果顺序自己从 1 数”的老问题：
// 编号来自知识库而不是本次检索的排序位置，跨轮引用也不会撞号。
type KnowledgeChunk struct {
	// ID 是片段在知识库里的固定数字编号，模型照抄它作为引用标记。
	ID int `json:"id"`
	// ChunkID 是切块时的稳定字符串标识，只用于和原始文档对齐，不对外当编号。
	ChunkID string `json:"chunk_id"`
	// SourceFile 是片段所属文件路径，回填引用时展示给用户。
	SourceFile string `json:"source_file"`
	// SourceTitle 是文档标题，可能为空。
	SourceTitle string `json:"source_title,omitempty"`
	// Section 是所在小节标题，可能为空。
	Section string `json:"section,omitempty"`
	// Score 是向量相似度，只作参考，不代表内容一定准确。
	Score float64 `json:"score"`
	// Content 是截断后的正文，开头已经拼好 [id] 前缀。
	Content string `json:"content"`
}

// SearchKnowledgeTool 检索企业知识库。
// 它是只读工具，不改变任何业务数据，因此不需要确认流程。
type SearchKnowledgeTool struct {
	// retriever 是检索器，同时也可为 nil（表示知识库未启用）。
	retriever *rag.Retriever
}

// NewSearchKnowledgeTool 创建知识库检索工具。
// 这里不校验 retriever 是否为空：为空时 Execute 会返回明确错误，
// 但正常情况下注册时会先判断，根本不会注册这个工具。
func NewSearchKnowledgeTool(retriever *rag.Retriever) *SearchKnowledgeTool {
	return &SearchKnowledgeTool{retriever: retriever}
}

// KnowledgeToolName 是知识库检索工具的名称。
// 主流程回填引用来源时也要用它从会话历史里认出检索结果，
// 所以这个名字是跨包共享的常量，不能随意改。
const KnowledgeToolName = "searchKnowledgeBase"

// Name 返回工具名，供注册表分发使用。
func (t *SearchKnowledgeTool) Name() string { return KnowledgeToolName }

// Schema 声明工具定义。
//
// 这里的描述特别长，是因为它同时承担了三个约束：什么时候必须查、什么时候不用重复查、引用编号怎么用。
// 模型不做我们希望的判断时，第一手段就是改这段描述，而不是改代码。
func (t *SearchKnowledgeTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name: t.Name(),
		Description: "检索企业知识库，返回与问题最相关的政策、规则、流程片段。" +
			// 强制检索条件：涉及稳定事实就必须查，不许凭印象作答。
			"只要回答需要依赖售后政策、时效、金额规则、办理流程、费用标准这类稳定事实，就必须先调用本工具，不得凭印象作答。" +
			// 允许跳过重复检索，这是在“工具化”和“每次都查”之间取的平衡。
			"本次对话里已经查过、话题没有变化的，不要重复检索。" +
			// 引用规则的完整说明，和服务端系统提示里的第 4 条互相呼应。
			"返回的每条片段都带 id，并且正文开头已经写好 [id] 形式的引用标记；" +
			"回答时直接照抄这个编号，它是片段在知识库里的固定编号，不是从 1 开始的顺序号，不要自己重新计数。" +
			// 划清能力边界：实时数据不在知识库里，必须走业务工具。
			"实时业务数据（订单状态、退款单状态）不属于知识库，请改用业务工具。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				// 提示“越具体越好”，因为向量检索对模糊长句的召回明显更差。
				"query": {Type: "string", Description: "检索用的自然语言问题或关键词，越具体越好。"},
				// 把默认值和上限写进描述，让模型知道边界，减少无效调用。
				"top_k": {Type: "integer", Description: "返回片段数量，默认 3，最多 5。"},
			},
			Required: []string{"query"},
		},
	}
}

// Execute 执行一次知识库检索。
//
// 顺序：解析参数 → 校验查询词 → 归一化 top_k → 检索 → 转成带编号的片段。
func (t *SearchKnowledgeTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	// 解析模型给的参数。top_k 传字符串会在这里失败。
	params, err := tool.ParseArguments[SearchKnowledgeParams](args)
	if err != nil {
		return nil, err
	}
	// 查询词为空时直接拒绝：空查询会返回一组随机相似的片段，
	// 模型拿到这些噪声反而更容易编答案。
	query := strings.TrimSpace(params.Query)
	if query == "" {
		return nil, fmt.Errorf("searchKnowledgeBase 参数校验失败：query 不能为空")
	}
	// 检索器为空说明知识库被降级了。按设计这个工具不该被注册，
	// 这里再判断一次是防止有人手工注册了它。
	if t.retriever == nil {
		return nil, fmt.Errorf("知识库未启用，无法检索")
	}

	// top_k 归一化：小于等于 0 用默认值，超过上限按上限截断。
	// 两个分支都不报错，因为模型传错数值是常见情况，纠正比报错更省一轮交互。
	topK := params.TopK
	if topK <= 0 {
		topK = knowledgeDefaultTopK
	}
	if topK > knowledgeMaxTopK {
		topK = knowledgeMaxTopK
	}

	// 真正检索。这里会调用向量模型把 query 转成向量，再和缓存里的片段向量算相似度。
	results, err := t.retriever.Search(ctx, query, topK)
	if err != nil {
		return nil, err
	}

	// 预分配结果切片，容量就是命中数量。
	chunks := make([]KnowledgeChunk, 0, len(results))
	for _, item := range results {
		// 先按字数截断正文，防止一条超长片段把上下文吃光。
		body := truncateKnowledgeContent(item.Content)
		chunks = append(chunks, KnowledgeChunk{
			// ChunkNo 是知识库里的固定编号，不是本次排序的下标。
			ID:          item.ChunkNo,
			ChunkID:     item.ChunkID,
			SourceFile:  item.SourceFile,
			SourceTitle: item.SourceTitle,
			Section:     item.Section,
			Score:       item.Score,
			// 编号直接写进正文：模型总结时是连着句子抄的，
			// 比让它去读 id 字段可靠得多。这是整个引用方案能work的关键细节。
			Content: fmt.Sprintf("[%d] %s", item.ChunkNo, body),
		})
	}
	return chunks, nil
}

// truncateKnowledgeContent 按字符数截断片段正文，保留可读的截断标记。
//
// 用 rune 切片而不是字节切片，因为中文一个字符占三字节，按字节截会切出乱码。
func truncateKnowledgeContent(content string) string {
	// 先清理两端空白，避免正文开头就是换行，浪费 token。
	content = strings.TrimSpace(content)
	// 转成 rune 切片后长度才是“字符数”。
	runes := []rune(content)
	// 没超限就原样返回，这是大多数情况。
	if len(runes) <= knowledgeMaxContentChars {
		return content
	}
	// 超限时截断并加标记，让模型知道自己看到的是不完整内容，必要时可以再查。
	return string(runes[:knowledgeMaxContentChars]) + "……（原文过长，已截断）"
}
