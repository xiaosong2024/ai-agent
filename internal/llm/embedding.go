// Package llm 除了 DeepSeek Chat Completions，也封装 OpenAI 兼容的文本向量客户端。
//
// 第一版使用 /embeddings 协议：调用方只需要提供 BaseURL、APIKey、Model 和 Dimension，
// 后续切换到智谱、阿里云百炼等兼容服务时，通常只需要修改 configs/config.json。
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// defaultEmbeddingTimeout 限制单次 Embedding 请求的最长时间。
	defaultEmbeddingTimeout = 60 * time.Second

	// defaultEmbeddingBatchSize 是单次请求携带的文本数量。
	// 不同服务商对批量大小和输入长度有限制，第一版使用保守值，后续可按模型调整。
	defaultEmbeddingBatchSize = 16
)

// EmbeddingOptions 是创建 Embedding 客户端所需的配置。
type EmbeddingOptions struct {
	APIKey    string        // 服务商 API Key，请求头使用 Bearer 鉴权
	BaseURL   string        // 接口根地址，例如 https://open.bigmodel.cn/api/paas/v4
	Model     string        // Embedding 模型名，例如 embedding-3
	Dimension int           // 期望向量维度；部分模型支持通过 dimensions 参数指定
	BatchSize int           // 单次请求最多发送多少条文本
	Timeout   time.Duration // HTTP 超时；为 0 时使用默认值
}

// EmbeddingClient 保存 Embedding 服务连接信息。
type EmbeddingClient struct {
	apiKey    string
	baseURL   string
	model     string
	dimension int
	batchSize int
	http      *http.Client
}

// NewEmbeddingClient 根据配置创建 Embedding 客户端。
// BaseURL 会去掉末尾斜杠，避免拼接出双斜杠；BatchSize 和 Timeout 为空时补默认值。
func NewEmbeddingClient(opt EmbeddingOptions) *EmbeddingClient {
	batchSize := opt.BatchSize
	if batchSize <= 0 {
		batchSize = defaultEmbeddingBatchSize
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = defaultEmbeddingTimeout
	}

	return &EmbeddingClient{
		apiKey:    strings.TrimSpace(opt.APIKey),
		baseURL:   strings.TrimRight(strings.TrimSpace(opt.BaseURL), "/"),
		model:     strings.TrimSpace(opt.Model),
		dimension: opt.Dimension,
		batchSize: batchSize,
		http:      &http.Client{Timeout: timeout},
	}
}

// Embed 对一组文本生成向量。
//
// 输入 texts 的顺序与返回 vectors 的顺序保持一致。
// 方法内部会按 batchSize 分批请求，避免一次提交过多 chunk。
// 如果服务端返回的向量数量与请求文本数量不一致，会直接报错，防止缓存错位。
func (c *EmbeddingClient) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	// 第一段：空输入直接返回，避免无意义请求；同时提前检查客户端必备配置。
	if len(texts) == 0 {
		return nil, nil
	}
	if c.apiKey == "" {
		return nil, fmt.Errorf("embedding.api_key 为空")
	}
	if c.baseURL == "" {
		return nil, fmt.Errorf("embedding.base_url 为空")
	}
	if c.model == "" {
		return nil, fmt.Errorf("embedding.model 为空")
	}

	// 第二段：按 batchSize 分批请求，避免一次提交过多 chunk 导致接口超时或超过服务商限制。
	result := make([][]float64, 0, len(texts))
	// 一次可以提交多个 chunk，假设总共有100个chunk，每次只提交10个
	for start := 0; start < len(texts); start += c.batchSize {
		end := start + c.batchSize
		if end > len(texts) {
			end = len(texts)
		}

		// 切出当前批次并调用单次 Embedding 接口。
		batch := texts[start:end]
		vectors, err := c.embedBatch(ctx, batch)
		if err != nil {
			return nil, fmt.Errorf("生成第 %d-%d 条向量失败: %w", start+1, end, err)
		}

		// 第三段：校验返回数量。数量不一致会导致 chunk 与向量错位，必须直接失败。
		if len(vectors) != len(batch) {
			return nil, fmt.Errorf("Embedding 服务返回向量数量 %d，与请求文本数量 %d 不一致", len(vectors), len(batch))
		}
		result = append(result, vectors...)
	}
	return result, nil
}

// embedBatch 调用一次 OpenAI 兼容的 /embeddings 接口。
func (c *EmbeddingClient) embedBatch(ctx context.Context, texts []string) ([][]float64, error) {
	// 第一段：构造 OpenAI 兼容请求体。Dimensions 为 0 时省略，让服务端使用模型默认维度。
	payload := embeddingRequest{
		Model:      c.model,
		Input:      texts,
		Dimensions: c.dimension,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("序列化 Embedding 请求失败: %w", err)
	}

	// 第二段：创建 POST /embeddings 请求，并设置 JSON 内容类型和 Bearer 鉴权头。
	url := c.baseURL + "/embeddings"
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("创建 Embedding 请求失败: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Authorization", "Bearer "+c.apiKey)

	// 第三段：发送 HTTP 请求；响应体必须关闭，避免连接资源泄漏。
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("请求 Embedding 接口失败: %w", err)
	}
	defer resp.Body.Close()

	// 第四段：读取原始响应体。保留原始文本是为了在 JSON 解析失败或 HTTP 错误时便于排错。
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("读取 Embedding 响应失败: %w", err)
	}

	// 第五段：解析响应，并依次检查业务错误、HTTP 状态码和 data 是否为空。
	var parsed embeddingResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 Embedding 响应失败: %w；原始响应: %s", err, string(raw))
	}
	if parsed.Error != nil {
		return nil, fmt.Errorf("Embedding 服务返回错误: %s", parsed.Error.Message)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Embedding HTTP %d: %s", resp.StatusCode, bytes.TrimSpace(raw))
	}
	if len(parsed.Data) == 0 {
		return nil, fmt.Errorf("Embedding 响应中没有 data")
	}

	// 第六段：按 index 把向量放回请求顺序。部分兼容服务可能不保证严格按输入顺序返回。
	vectors := make([][]float64, len(texts))
	for _, item := range parsed.Data {
		// 校验 index 范围，防止服务端返回越界下标导致数组写入异常。
		if item.Index < 0 || item.Index >= len(vectors) {
			return nil, fmt.Errorf("Embedding 返回的 index=%d 超出请求范围 0-%d", item.Index, len(vectors)-1)
		}
		// 校验向量非空，避免把空数组当成有效 embedding。
		if len(item.Embedding) == 0 {
			return nil, fmt.Errorf("Embedding 返回的第 %d 条向量为空", item.Index)
		}
		// 如果配置了期望维度，就强制校验实际返回维度，避免不同模型/维度混入同一缓存。
		if c.dimension > 0 && len(item.Embedding) != c.dimension {
			return nil, fmt.Errorf("Embedding 维度为 %d，与配置 dimension=%d 不一致", len(item.Embedding), c.dimension)
		}
		vectors[item.Index] = item.Embedding
	}

	// 第七段：检查每个请求位置都有向量，避免后续把 nil 向量写入缓存。
	for i, vector := range vectors {
		if vector == nil {
			return nil, fmt.Errorf("Embedding 响应缺少第 %d 条向量", i+1)
		}
	}
	return vectors, nil
}

// embeddingRequest 是 OpenAI 兼容 Embedding 请求体。
// Dimensions 为 0 时省略，让服务端使用模型默认维度。
type embeddingRequest struct {
	Model      string   `json:"model"`
	Input      []string `json:"input"`
	Dimensions int      `json:"dimensions,omitempty"`
}

// embeddingResponse 是 OpenAI 兼容 Embedding 响应体。
type embeddingResponse struct {
	Data []struct {
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	Error *struct {
		Message string `json:"message"`
		Type    string `json:"type"`
	} `json:"error,omitempty"`
}
