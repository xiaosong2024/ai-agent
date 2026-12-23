// 本文件负责读取和过滤本地切块结果。
// 它不调用 Embedding API，也不做向量检索；向量检索会在后续 RAG 模块中扩展。
package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// LoadChunks 读取本地切块结果 knowledge/.cache/chunks.json。
//
// path 为空时使用 DefaultChunkOutPath。文件不存在、JSON 格式错误或没有 chunk 都会返回错误，
// 并在错误信息中提示先运行 chunk，避免后续检索时拿到空数据。
//
// 第一阶段只加载文本块；后续向量缓存会在同一套缓存目录中扩展。
func LoadChunks(path string) (*ChunkFile, error) {
	if path == "" {
		path = DefaultChunkOutPath
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取切块文件 %s 失败，请先运行 go run ./cmd/agent chunk: %w", path, err)
	}

	var file ChunkFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("解析切块文件 %s 失败: %w", path, err)
	}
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
// 这是第一版单门店隔离的最小实现；后续 RAG 检索也必须在相似度排序前先做门店过滤。
func FilterChunksByStore(chunks []Chunk, storeID string) []Chunk {
	storeID = normalizeStoreID(storeID)
	if storeID == "" || storeID == "ALL" {
		return chunks
	}

	filtered := make([]Chunk, 0, len(chunks))
	for _, chunk := range chunks {
		if normalizeStoreID(chunk.StoreID) == storeID {
			filtered = append(filtered, chunk)
		}
	}
	return filtered
}
