// 本文件负责读取和过滤本地切块结果。
// 它不调用 Embedding API，也不做向量检索；向量检索在 retriever.go 里。
// 单独拆一个文件是因为“读缓存”和“算相似度”是两件事，混在一起会让两边都难改。
package rag

import (
	// encoding/json 解析切块缓存文件。
	"encoding/json"
	// fmt 构造带操作指引的错误信息。
	"fmt"
	// os 读取文件。
	"os"
)

// LoadChunks 读取本地切块结果 knowledge/.cache/chunks.json。
//
// path 为空时使用 DefaultChunkOutPath。文件不存在、JSON 格式错误或没有 chunk 都会返回错误，
// 并在错误信息中提示先运行 chunk，避免后续检索时拿到空数据。
//
// 第一阶段只加载文本块；后续向量缓存会在同一套缓存目录中扩展。
func LoadChunks(path string) (*ChunkFile, error) {
	// 路径为空时用默认值，保证调用方不必关心具体位置。
	if path == "" {
		path = DefaultChunkOutPath
	}
	// 一次性读入整个文件。切片文件只有几百 KB，整读最简单。
	raw, err := os.ReadFile(path)
	// 文件不存在是最常见的失败，所以错误信息里直接写出该跑什么命令，
	// 让使用者不用去翻文档。
	if err != nil {
		return nil, fmt.Errorf("读取切块文件 %s 失败，请先运行 go run ./cmd/agent chunk: %w", path, err)
	}

	// 解析成缓存结构。
	var file ChunkFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("解析切块文件 %s 失败: %w", path, err)
	}
	// 空切片文件等于没有可用知识，必须报错而不是返回空集合：
	// 空集合会让检索静默返回 0 条，模型只能说“查不到”，问题很难定位。
	if len(file.Chunks) == 0 {
		return nil, fmt.Errorf("切块文件 %s 中没有 chunk", path)
	}
	return &file, nil
}

// FilterChunksByStore 按 store_id 过滤 chunk。
//
// storeID 为空或 ALL 时不做门店过滤，返回原始切片；否则只保留归一化后门店 ID 相同的 chunk。
// 这里返回新切片，不修改调用方传入的 chunks，避免后续统计或检索受到影响。
//
// 这是第一版单门店隔离的最小实现；后续 RAG 检索也必须在相似度排序前先做门店过滤，
// 否则排在前面的可能全是别的门店的规则，召回质量会很差。
func FilterChunksByStore(chunks []Chunk, storeID string) []Chunk {
	// 先归一化，避免 STORE_001 和 store-001 这类写法差异导致过滤失效。
	storeID = normalizeStoreID(storeID)
	// 空或 ALL 表示“不按门店过滤”，直接返回原切片（不复制，省一次分配）。
	if storeID == "" || storeID == "ALL" {
		return chunks
	}

	// 预分配容量，上限就是原切片长度。
	filtered := make([]Chunk, 0, len(chunks))
	for _, chunk := range chunks {
		// 每个 chunk 的门店标识也要归一化后再比较，两侧口径必须一致。
		if normalizeStoreID(chunk.StoreID) == storeID {
			filtered = append(filtered, chunk)
		}
	}
	return filtered
}
