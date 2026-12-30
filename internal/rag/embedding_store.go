// 本文件负责把 chunk 向量缓存到本地 JSON 文件。
//
// 第一版不使用第三方向量数据库：
//   - embed 命令读取 chunks.json，调用 Embedding API，然后写 chunks.embeddings.json；
//   - 主服务启动时只读取 chunks.embeddings.json 到内存；
//   - 检索时用用户问题向量和缓存向量做余弦相似度计算。
//
// 这么做的前提是知识库规模小（当前一百多条），全量放内存完全够用。
package rag

import (
	// encoding/json 序列化和解析缓存文件。
	"encoding/json"
	// fmt 构造带路径的错误信息。
	"fmt"
	// os 读写文件和创建目录。
	"os"
	// path/filepath 取目录部分。
	"path/filepath"
	// time 记录生成时间。
	"time"
)

const (
	// DefaultEmbeddingOutPath 是向量缓存的默认输出路径。
	// 该文件位于 knowledge/.cache/，已经被 .gitignore 忽略——它是可重建的产物，不该进版本库。
	DefaultEmbeddingOutPath = "knowledge/.cache/chunks.embeddings.json"

	// DefaultEmbeddingModel 仅用于缓存元数据缺失时的兜底展示。
	DefaultEmbeddingModel = "unknown"
)

// EmbeddingRecord 是单个 chunk 对应的向量缓存记录。
//
// 字段说明：
//   - ChunkID：与 chunks.json 中 chunk 的 Key 一一对应（注意不是数字编号）；
//   - ContentHash：记录生成向量时的 chunk 正文哈希，后续可用于判断是否需要重新生成；
//   - Embedding：浮点向量，JSON 中会保存为数字数组；
//   - Dimension：该向量的维度，加载时用于快速校验。
type EmbeddingRecord struct {
	// ChunkID 存的是chunk.Key，稳定不变；数字编号会随重新切块变化，不能挂这里。
	ChunkID string `json:"chunk_id"`
	// DocID 是文档标识，可为空。
	DocID string `json:"doc_id,omitempty"`
	// StoreID 是门店标识，参与后续的隔离检索。
	StoreID string `json:"store_id"`
	// SourceFile 是来源文件路径。
	SourceFile string `json:"source_file"`
	// ChunkIndex 是片段在文档内的顺序。
	ChunkIndex int `json:"chunk_index"`
	// ContentHash 是正文哈希，用于判断内容变了没有、要不要重算向量。
	ContentHash string `json:"content_hash"`
	// Dimension 是本条向量的维度，加载时和顶层维度交叉校验。
	Dimension int `json:"dimension"`
	// Embedding 是向量本体，JSON 里是一长串数字。
	Embedding []float64 `json:"embedding"`
	// GeneratedAt 是这条向量的生成时间。
	GeneratedAt time.Time `json:"generated_at"`
}

// EmbeddingFile 是 chunks.embeddings.json 的顶层结构。
//
// Version 用于以后缓存格式升级；Model 和 Dimension 记录生成环境，
// 避免用不同模型或不同维度的向量混在一起检索——混用会让相似度完全失去意义。
type EmbeddingFile struct {
	// Version 是格式版本，当前为 1。
	Version int `json:"version"`
	// Model 是生成这些向量的模型名。
	Model string `json:"model"`
	// Dimension 是统一的向量维度，每条记录都必须和它一致。
	Dimension int `json:"dimension"`
	// GeneratedAt 是整份缓存的生成时间。
	GeneratedAt time.Time `json:"generated_at"`
	// TotalChunks 是记录总数，便于快速核对。
	TotalChunks int `json:"total_chunks"`
	// Records 是全部向量记录。
	Records []EmbeddingRecord `json:"records"`
}

// EmbeddingOptions 控制向量缓存生成和写入。
type EmbeddingOptions struct {
	// ChunkPath 是 chunks.json 路径。
	ChunkPath string // chunks.json 路径
	// OutputPath 是向量缓存输出路径。
	OutputPath string // chunks.embeddings.json 输出路径
	// Model 是模型名，会写进缓存元数据。
	Model string // Embedding 模型名，写入缓存元数据
	// Dimension 是期望维度，0 表示用服务端默认。
	Dimension int // 期望向量维度；0 表示使用服务端默认维度
}

// EmbeddingSummary 返回 embed 命令的统计信息。
// 命令行跑完 embed 后用它打印一份摘要，便于确认写到了哪个文件、多少条。
type EmbeddingSummary struct {
	// ChunkPath 是读取的切片文件。
	ChunkPath string
	// OutputPath 是写入的缓存文件。
	OutputPath string
	// Model 是使用的模型。
	Model string
	// Dimension 是向量维度。
	Dimension int
	// TotalChunks 是记录条数。
	TotalChunks int
}

// LoadEmbeddingFile 读取本地向量缓存文件。
//
// 文件不存在时返回错误，由调用方决定是提示先执行 embed，还是进入降级模式。
// 读取后会做基础结构校验，避免主服务把空文件或损坏文件当成可用缓存。
func LoadEmbeddingFile(path string) (*EmbeddingFile, error) {
	// 第一段：读取本地向量缓存文件；文件不存在时由调用方决定是提示先执行 embed，还是进入降级模式。
	raw, err := os.ReadFile(path)
	// 这里不判断 ErrNotExist，因为“没有缓存”和“读不了”对调用方的处理是一样的：
	// 都是知识库不可用，服务降级。
	if err != nil {
		return nil, fmt.Errorf("读取向量缓存 %s 失败: %w", path, err)
	}

	// 第二段：把 JSON 解析成缓存结构。
	// 文件被截断（比如写成 0 字节）时这里会报 unexpected end of JSON input，
	// 这正是我们之前遇到的真实故障。
	var file EmbeddingFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("解析向量缓存 %s 失败: %w", path, err)
	}

	// 第三段：校验顶层缓存必须有记录和有效维度，避免主服务加载空文件。
	// 空缓存如果被放行，检索会永远返回 0 条，模型只能说“查不到”，问题极难定位。
	if len(file.Records) == 0 {
		return nil, fmt.Errorf("向量缓存 %s 中没有记录", path)
	}
	if file.Dimension <= 0 {
		return nil, fmt.Errorf("向量缓存 %s 缺少有效 dimension", path)
	}

	// 第四段：逐条检查关键字段和向量长度，尽早发现缓存文件被截断、chunk_id 重复或模型维度不一致。
	// 用集合记录已出现的 chunk_id，顺便预分配容量。
	seen := make(map[string]struct{}, len(file.Records))
	for i, record := range file.Records {
		// chunk_id 是向量记录和 chunks.json 关联的关键，不能为空。
		if record.ChunkID == "" {
			return nil, fmt.Errorf("向量缓存第 %d 条记录缺少 chunk_id", i+1)
		}
		// 同一个 chunk_id 出现多次会导致检索时命中歧义，因此直接报错。
		if _, exists := seen[record.ChunkID]; exists {
			return nil, fmt.Errorf("向量缓存中 chunk_id 重复: %s", record.ChunkID)
		}
		seen[record.ChunkID] = struct{}{}

		// 向量不能为空，否则无法计算相似度。
		if len(record.Embedding) == 0 {
			return nil, fmt.Errorf("向量缓存第 %d 条记录缺少 embedding", i+1)
		}
		// 记录自身 dimension 与实际向量长度要一致。
		if record.Dimension > 0 && len(record.Embedding) != record.Dimension {
			return nil, fmt.Errorf("向量缓存第 %d 条记录维度不一致: 记录=%d, 缓存=%d", i+1, len(record.Embedding), record.Dimension)
		}
		// 单条向量维度还要和顶层 dimension 一致，防止不同模型/维度的向量混在同一个缓存文件中。
		if len(record.Embedding) != file.Dimension {
			return nil, fmt.Errorf("向量缓存第 %d 条记录维度 %d 与顶层 dimension %d 不一致", i+1, len(record.Embedding), file.Dimension)
		}
	}

	return &file, nil
}

// WriteEmbeddingFile 把向量缓存以缩进 JSON 写入 outputPath。
//
// 写入前会创建父目录；使用临时文件再重命名可以降低写到一半导致缓存损坏的风险。
func WriteEmbeddingFile(outputPath, model string, dimension int, records []EmbeddingRecord) error {
	// 第一段：补全默认输出路径、模型名和维度，避免缓存元数据出现空值。
	if outputPath == "" {
		outputPath = DefaultEmbeddingOutPath
	}
	// 模型名缺失时写 unknown，至少让人知道这是未知来源。
	if model == "" {
		model = DefaultEmbeddingModel
	}
	// 维度没配置时取第一条向量的实际长度。
	if dimension <= 0 && len(records) > 0 {
		dimension = len(records[0].Embedding)
	}

	// 第二段：组装顶层缓存结构，记录版本、模型、维度、生成时间和记录数。
	// 用 UTC 时间，避免不同时区机器生成的缓存时间打架。
	now := time.Now().UTC()
	file := EmbeddingFile{
		Version:     1,
		Model:       model,
		Dimension:   dimension,
		GeneratedAt: now,
		TotalChunks: len(records),
		Records:     records,
	}

	// 第三段：序列化为缩进 JSON，方便人工检查；程序读取时不依赖缩进格式。
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化向量缓存失败: %w", err)
	}

	// 第四段：确保输出目录存在，例如 knowledge/.cache。
	dir := filepath.Dir(outputPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建向量缓存目录 %s 失败: %w", dir, err)
	}

	// 第五段：先写临时文件，再原子替换正式文件，降低写到一半导致缓存损坏的风险。
	// 注意：临时文件和目标必须同目录，否则 rename 可能跨文件系统而失败。
	tmpPath := outputPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return fmt.Errorf("写入临时向量缓存 %s 失败: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, outputPath); err != nil {
		return fmt.Errorf("替换向量缓存 %s 失败: %w", outputPath, err)
	}
	return nil
}

// BuildEmbeddingRecords 把 chunks 与向量结果按顺序组装成缓存记录。
//
// 该函数不调用网络，只负责数据对齐和元数据填充。
// vectors 的数量必须与 chunks 一致，否则说明上游 Embedding 分批逻辑有问题。
func BuildEmbeddingRecords(chunks []Chunk, vectors [][]float64, model string, dimension int) ([]EmbeddingRecord, error) {
	// 第一段：先确认 chunk 和向量数量一致，否则说明上游分批或响应回填逻辑出现错位。
	// 数量不一致是最危险的情况：错位后每条向量都对错了正文，检索结果会完全不可信。
	if len(chunks) != len(vectors) {
		return nil, fmt.Errorf("chunk 数量 %d 与向量数量 %d 不一致", len(chunks), len(vectors))
	}
	// 未显式传入维度时，用第一条向量的实际长度作为缓存维度。
	if dimension <= 0 && len(vectors) > 0 {
		dimension = len(vectors[0])
	}

	// 第二段：按相同下标把 chunk 元数据和向量组装成缓存记录。
	// ChunkID 存的是 chunk.Key（稳定字符串标识），不是数字编号：
	// 编号会随知识库重排变化，向量缓存不能挂在会变的值上。
	now := time.Now().UTC()
	records := make([]EmbeddingRecord, 0, len(chunks))
	for i, chunk := range chunks {
		// 按同一下标取向量，这是“数量已校验”之后才安全的前提。
		vector := vectors[i]

		// 校验当前向量非空，避免写入无效记录。
		if len(vector) == 0 {
			return nil, fmt.Errorf("第 %d 个 chunk 的向量为空: %s", i+1, chunk.Key)
		}
		// 校验当前向量维度与期望维度一致。
		if dimension > 0 && len(vector) != dimension {
			return nil, fmt.Errorf("chunk %s 的向量维度 %d 与配置维度 %d 不一致", chunk.Key, len(vector), dimension)
		}

		// 只保存检索和溯源需要的元数据；chunk 正文不重复写入向量缓存，避免文件过大。
		// 正文在 chunks.json 里已经有了，靠 ChunkID 关联即可，重复存会让缓存体积翻倍。
		records = append(records, EmbeddingRecord{
			ChunkID:     chunk.Key,
			DocID:       chunk.DocID,
			StoreID:     chunk.StoreID,
			SourceFile:  chunk.SourceFile,
			ChunkIndex:  chunk.ChunkIndex,
			ContentHash: chunk.ContentHash,
			Dimension:   len(vector),
			Embedding:   vector,
			GeneratedAt: now,
		})
	}
	return records, nil
}
