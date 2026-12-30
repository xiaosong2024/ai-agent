// 本文件负责第二周最小 RAG 闭环中的本地检索能力。
//
// 第一版不引入 Qdrant、pgvector 等第三方向量数据库：
//   - 启动时读取 chunks.json 和 chunks.embeddings.json；
//   - 在内存中建立 chunk_id 索引；
//   - 对用户问题生成查询向量；
//   - 用余弦相似度排序并返回 Top-K 原始 chunk。
//
// 知识库只有一百多个片段，全内存线性扫描完全够用，引入向量库只会增加运维成本。
package rag

import (
	// context 让查询向量的生成能响应超时和取消。
	"context"
	// fmt 构造带上下文的错误信息。
	"fmt"
	// math 提供开方，用于计算向量模长。
	"math"
	// sort 做相似度排序。
	"sort"
	// strings 清理查询文本。
	"strings"

	// llm 提供向量客户端，用来把查询文本转成向量。
	"ai-agent/internal/llm"
)

// DefaultTopK 是本地检索默认返回的 chunk 数量。
// 第一版固定为 5，先观察召回效果；后续再迁移到配置项。
const DefaultTopK = 5

// SearchResult 是一条检索结果。
//
// 它把向量缓存中的相似度信息和 chunks.json 中的正文、来源信息合并在一起，
// 后续拼装 Prompt 时只需要使用这个结构，不必再次分别查两个文件。
type SearchResult struct {
	// ChunkID 是切块时的稳定字符串标识，用于回查和日志定位。
	ChunkID string `json:"chunk_id"`
	// ChunkNo 是片段在知识库里的固定数字编号，模型引用时用的就是它。
	ChunkNo int `json:"no"`
	// Score 是余弦相似度，范围 -1 到 1，越大越相关。
	Score float64 `json:"score"`
	// Content 是片段正文，会原样送给模型。
	Content string `json:"content"`
	// SourceFile 是来源文件路径，回填引用时展示。
	SourceFile string `json:"source_file"`
	// SourceTitle 是文档标题，可能为空。
	SourceTitle string `json:"source_title,omitempty"`
	// Section 是所在小节，可能为空。
	Section string `json:"section,omitempty"`
	// ChunkIndex 是片段在原文中的顺序，用于同分时稳定排序。
	ChunkIndex int `json:"chunk_index"`
	// StoreID 是门店标识，当前只作为元数据，不参与过滤。
	StoreID string `json:"store_id,omitempty"`
}

// Retriever 保存本地 chunk 和向量缓存的内存索引。
//
// chunksByKey 用于通过向量记录里的 chunk_id（即 chunk 的稳定 Key）回查正文；
// 每个 chunk 自带数字 ID，检索结果直接把它交给模型当引用编号；
// vectors 保存可直接参与相似度计算的向量记录。
// 构造完成后这两个字段只读，所以不需要加锁，天然并发安全。
type Retriever struct {
	// chunksByKey 的键是稳定 Key，不是数字 ID：数字 ID 会随重新切块变化，
	// 向量缓存挂在 Key 上才能跨版本复用。
	chunksByKey map[string]Chunk
	// vectors 是全部片段向量，检索时全量扫描。
	vectors []EmbeddingRecord
	// embedder 用于把查询文本转成向量，可为 nil（此时只能加载索引不能检索）。
	embedder *llm.EmbeddingClient
}

// NewRetriever 加载切块文件和向量缓存，并创建检索器。
//
// chunkPath 和 embeddingPath 为空时使用默认缓存路径。
// embedder 用于把用户当前问题转换成查询向量；它可以为空，此时只能加载索引，
// 但 Search 方法会返回错误，要求调用方传入可用的 Embedding 客户端。
func NewRetriever(chunkPath, embeddingPath string, embedder *llm.EmbeddingClient) (*Retriever, error) {
	// 第一段：补全默认缓存路径，保证命令行和后续主服务使用同一套文件位置。
	if chunkPath == "" {
		chunkPath = DefaultChunkOutPath
	}
	if embeddingPath == "" {
		embeddingPath = DefaultEmbeddingOutPath
	}

	// 第二段：读取 chunks.json，建立 chunk Key 到原始 chunk 的索引。
	chunkFile, err := LoadChunks(chunkPath)
	if err != nil {
		return nil, err
	}
	// 预分配容量，避免插入过程中反复扩容。
	chunksByKey := make(map[string]Chunk, len(chunkFile.Chunks))
	for _, chunk := range chunkFile.Chunks {
		// Key 是向量缓存的关联键，缺了就无法把向量和正文对上。
		if chunk.Key == "" {
			return nil, fmt.Errorf("chunks.json 中存在缺少 key 的 chunk，请重新运行 chunk 命令生成")
		}
		// 数字 ID 是模型引用编号，缺了引用就无从谈起。
		if chunk.ID <= 0 {
			return nil, fmt.Errorf("chunks.json 中存在缺少数字 id 的 chunk，请重新运行 chunk 命令生成")
		}
		// Key 重复会导致后写的覆盖先写的，静默丢片段，所以必须在这里拦住。
		if _, exists := chunksByKey[chunk.Key]; exists {
			return nil, fmt.Errorf("chunks.json 中 chunk key 重复: %s", chunk.Key)
		}
		chunksByKey[chunk.Key] = chunk
	}

	// 第三段：读取向量缓存。缓存内部已经做过非空、重复和维度校验。
	embeddingFile, err := LoadEmbeddingFile(embeddingPath)
	if err != nil {
		return nil, err
	}

	// 第四段：确认每条向量都能回查到原始 chunk，避免检索出无法提供正文的结果。
	// 常见成因是只重跑了 chunk 没重跑 embed，两边对不上。
	vectors := make([]EmbeddingRecord, 0, len(embeddingFile.Records))
	for _, record := range embeddingFile.Records {
		if _, ok := chunksByKey[record.ChunkID]; !ok {
			return nil, fmt.Errorf("向量缓存中的 chunk_id 在 chunks.json 中不存在: %s", record.ChunkID)
		}
		vectors = append(vectors, record)
	}

	return &Retriever{
		chunksByKey: chunksByKey,
		vectors:     vectors,
		embedder:    embedder,
	}, nil
}

// Search 对用户问题生成查询向量，计算余弦相似度并返回 Top-K 结果。
//
// topK 小于等于 0 时使用 DefaultTopK。当前单店铺版本不做 store_id 过滤，
// 所有缓存 chunk 都参与排序；store_id 只作为结果元数据保留。
func (r *Retriever) Search(ctx context.Context, query string, topK int) ([]SearchResult, error) {
	// 第一段：校验查询文本和 Embedding 客户端，避免空问题或未配置 Embedding 时继续计算。
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, fmt.Errorf("检索问题不能为空")
	}
	// 没有向量客户端就无法把问题转成向量，检索不可能进行。
	if r.embedder == nil {
		return nil, fmt.Errorf("检索器缺少 Embedding 客户端，无法生成查询向量")
	}
	// 没有缓存向量说明知识库是空的，直接报错比返回空结果更清楚。
	if len(r.vectors) == 0 {
		return nil, fmt.Errorf("向量缓存中没有可检索记录")
	}
	// topK 非法时用默认值，避免上层传 0 导致返回空。
	if topK <= 0 {
		topK = DefaultTopK
	}

	// 第二段：只对用户当前问题生成一个查询向量，不重新生成全部 chunk 向量。
	// 这是 RAG 省成本的核心：片段向量是离线算好的，线上每次只算一个问题。
	queryVectors, err := r.embedder.Embed(ctx, []string{query})
	if err != nil {
		return nil, fmt.Errorf("生成查询向量失败: %w", err)
	}
	// 必须恰好返回一条，且向量非空，否则后面计算全错。
	if len(queryVectors) != 1 || len(queryVectors[0]) == 0 {
		return nil, fmt.Errorf("Embedding 服务未返回有效查询向量")
	}
	queryVector := queryVectors[0]

	// 第三段：遍历缓存向量计算相似度，并把向量记录与原始 chunk 合并成检索结果。
	// 容量取 topK 与总数中的较小值：结果不会超过 topK，也不会超过总数。
	results := make([]SearchResult, 0, minInt(topK, len(r.vectors)))
	for _, record := range r.vectors {
		// 维度不一致的记录不能参与余弦计算；正常缓存已校验，这里再做一次运行时保护。
		// 换过模型或维度配置时会出现这种情况，跳过比报错更稳妥。
		if len(record.Embedding) != len(queryVector) {
			continue
		}

		// 计算余弦相似度。
		score, err := cosineSimilarity(queryVector, record.Embedding)
		if err != nil {
			return nil, fmt.Errorf("计算 chunk %s 相似度失败: %w", record.ChunkID, err)
		}

		// 回查原始正文。构造时已校验过存在性，这里理论上不会失败，
		// 但仍要判断，避免将来有人绕过构造函数直接造 Retriever。
		chunk, ok := r.chunksByKey[record.ChunkID]
		if !ok {
			return nil, fmt.Errorf("向量记录对应的 chunk 不存在: %s", record.ChunkID)
		}

		// 合并向量信息和正文信息，产出一条完整结果。
		results = append(results, SearchResult{
			ChunkID: chunk.Key,
			// ChunkNo 是知识库固定编号，模型引用时用它，不是本次排序位置。
			ChunkNo:     chunk.ID,
			Score:       score,
			Content:     chunk.Content,
			SourceFile:  chunk.SourceFile,
			SourceTitle: chunk.SourceTitle,
			Section:     chunk.Section,
			ChunkIndex:  chunk.ChunkIndex,
			StoreID:     chunk.StoreID,
		})
	}

	// 第四段：按相似度从高到低排序。分数相同时按来源文件和 chunk 序号稳定排序。
	// 同分时用文件和序号做次级排序，保证同样输入每次返回同样顺序，便于复现问题。
	sort.SliceStable(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		if results[i].SourceFile != results[j].SourceFile {
			return results[i].SourceFile < results[j].SourceFile
		}
		return results[i].ChunkIndex < results[j].ChunkIndex
	})

	// 第五段：截取 Top-K。若缓存记录少于 K，就返回全部结果。
	if len(results) > topK {
		results = results[:topK]
	}
	return results, nil
}

// cosineSimilarity 计算两个等长浮点向量的余弦相似度。
//
// 公式：dot(a,b) / (norm(a) * norm(b))。
// 零向量无法定义夹角，因此直接返回错误，避免除零。
func cosineSimilarity(a, b []float64) (float64, error) {
	// 第一段：先校验长度，防止调用方传入维度不同的向量。
	if len(a) != len(b) {
		return 0, fmt.Errorf("向量维度不一致: %d vs %d", len(a), len(b))
	}

	// 第二段：累加点积和两个向量的平方模长。
	// 一趟循环同时算出三个量，比分开算两次省一次遍历。
	var dot, normA, normB float64
	for i := range a {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}

	// 第三段：模长为 0 时无法计算余弦相似度，直接报错。
	// 零向量通常意味着上游返回了空数据或全零占位值。
	if normA == 0 || normB == 0 {
		return 0, fmt.Errorf("存在零向量，无法计算余弦相似度")
	}

	// 第四段：用点积除以模长乘积，并把浮点误差轻微钳制到 [-1, 1]。
	// 不钳制的话可能算出 1.0000000002，下游做阈值判断时会出意外。
	score := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if score > 1 {
		score = 1
	}
	if score < -1 {
		score = -1
	}
	return score, nil
}

// minInt 返回两个整数中的较小值，用于初始化结果切片容量。
// Go 标准库的 min 需要较新版本，这里保留一个小工具函数更稳妥。
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
