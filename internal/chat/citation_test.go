package chat

import (
	// testing 提供测试框架。
	"testing"

	// llm 提供消息结构，用来伪造历史里的工具消息。
	"ai-agent/internal/llm"
	// session 提供会话，引用索引就是从它里面扫出来的。
	"ai-agent/internal/session"
	// tools 提供知识库工具名，判断某条工具消息是不是检索结果靠它。
	"ai-agent/internal/tool/tools"
)

// 断一轮：模型复用了历史里的检索结果、本轮没有重新检索时，引用依然要能回填来源。
// 这正是“有记忆的助手”该有的行为：资料记得住，引用也照样能溯源。
func TestBuildCitationsFromHistory(t *testing.T) {
	sess := session.New("u-test")

	// 模拟上一轮知识库工具返回的两条片段，id 是片段在知识库里的固定编号。
	// 注意正文里也带了 [1]、[2] 标记，那是给模型看的编号提示。
	chunkJSON := `[{"id":1,"chunk_id":"c1","source_file":"规则.md","section":"退款","score":0.9,"content":"[1] 正文一"},` +
		`{"id":2,"chunk_id":"c2","source_file":"协议.md","section":"订单","score":0.8,"content":"[2] 正文二"}]`
	content := chunkJSON
	sess.Append(llm.Message{
		Role:    "tool",
		Name:    tools.KnowledgeToolName,
		Content: &content,
	})

	// 本轮模型没有调用任何工具，直接沿用了上一轮的结论。
	// [9] 是模型编出来的编号，回填时应该被丢掉，而不是硬凑一个来源。
	answer := "退款要在七天之内申请 [1]，订单修改以协议为准 [2]，另外 [9] 是编的。"
	citations := buildCitations(answer, buildCitationIndex(sess))

	// 只有 1 和 2 能回填，所以是 2 条而不是 3 条。
	if len(citations) != 2 {
		t.Fatalf("期望 2 条引用，实际 %d 条：%+v", len(citations), citations)
	}
	// 编号到来源的映射必须准确，错了比没有更糟。
	if citations[0].Index != 1 || citations[0].SourceFile != "规则.md" {
		t.Fatalf("第 1 条引用映射错误：%+v", citations[0])
	}
	if citations[1].Index != 2 || citations[1].SourceFile != "协议.md" {
		t.Fatalf("第 2 条引用映射错误：%+v", citations[1])
	}
}

// 断二轮：编号来自知识库而不是从 1 顺着排，两批检索的编号互不覆盖。
//
// 这正是改造要解决的真实场景：第一批命中 1、2 号，第二批命中知识库里靠后的
// 247、248 号。模型回到老话题引用 1 号时，来源不能被第二批顶掉。
func TestBuildCitationsKeepsBatchesDistinct(t *testing.T) {
	sess := session.New("u-test")

	// 两批检索结果模拟不同的知识库命中，编号明显不相邻。
	firstBatch := `[{"id":1,"chunk_id":"e1","source_file":"员工福利.md","score":0.8,"content":"[1] 福利"},` +
		`{"id":2,"chunk_id":"e2","source_file":"考勤.md","score":0.7,"content":"[2] 考勤"}]`
	secondBatch := `[{"id":247,"chunk_id":"d1","source_file":"配送.md","score":0.9,"content":"[247] 配送"},` +
		`{"id":248,"chunk_id":"d2","source_file":"时效.md","score":0.6,"content":"[248] 时效"}]`
	// 必须用不同变量取地址，否则两条消息会指向同一个字符串变量。
	first, second := firstBatch, secondBatch
	sess.Append(llm.Message{Role: "tool", Name: tools.KnowledgeToolName, Content: &first})
	sess.Append(llm.Message{Role: "tool", Name: tools.KnowledgeToolName, Content: &second})

	// 回答里同时引用了两批的编号。
	citations := buildCitations("福利按 [1]，配送按 [247]，时效看 [248]", buildCitationIndex(sess))
	if len(citations) != 3 {
		t.Fatalf("期望 3 条引用，实际 %d 条：%+v", len(citations), citations)
	}

	// 1 号必须仍然指向第一批的来源，这是本次改造的核心断言。
	if citations[0].Index != 1 || citations[0].SourceFile != "员工福利.md" {
		t.Fatalf("1 号引用被后一批覆盖了：%+v", citations[0])
	}
	if citations[1].Index != 247 || citations[1].SourceFile != "配送.md" {
		t.Fatalf("247 号引用映射错误：%+v", citations[1])
	}
	if citations[2].Index != 248 || citations[2].SourceFile != "时效.md" {
		t.Fatalf("248 号引用映射错误：%+v", citations[2])
	}
}

// 历史里没有知识库结果时不应凭空造引用。
// 这条防线很重要：宁可少给来源，也不能编一个出处。
func TestBuildCitationsWithoutHistory(t *testing.T) {
	sess := session.New("u-test")
	// 索引为空，任何编号都回填不了。
	if got := buildCitations("随便说一句 [1]", buildCitationIndex(sess)); len(got) != 0 {
		t.Fatalf("没有检索历史时不应生成引用，实际 %+v", got)
	}
}
