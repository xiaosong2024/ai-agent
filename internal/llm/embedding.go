// Package llm 除了 DeepSeek Chat Completions，也封装 OpenAI 兼容的文本向量客户端。
//
// 第一版使用 /embeddings 协议：调用方只需要提供 BaseURL、APIKey、Model 和 Dimension，
// 后续切换到智谱、阿里云百炼等兼容服务时，通常只需要修改 configs/config.json。
// 这就是“按协议编程而不是按厂商编程”的好处——换服务商不动代码。
package llm

import (
	// bytes 把请求体包装成读取器，也用于打印原始响应。
	"bytes"
	// context 让超时和取消传递到 HTTP 请求。
	"context"
	// encoding/json 序列化请求、解析响应。
	"encoding/json"
	// fmt 包装错误信息。
	"fmt"
	// io 读取响应体。
	"io"
	// net/http 发请求。
	"net/http"
	// strings 清理配置里的空白和末尾斜杠。
	"strings"
	// time 声明超时。
	"time"
)

const (
	// defaultEmbeddingTimeout 限制单次 Embedding 请求的最长时间。
	// 一批 16 条文本通常几百毫秒就返回，60 秒是给网络抖动留的余量。
	defaultEmbeddingTimeout = 60 * time.Second

	// defaultEmbeddingBatchSize 是单次请求携带的文本数量。
	// 不同服务商对批量大小和输入长度有限制，第一版使用保守值，后续可按模型调整。
	defaultEmbeddingBatchSize = 16
)

// EmbeddingOptions 是创建 Embedding 客户端所需的配置。
type EmbeddingOptions struct {
	// APIKey 用于 Bearer 鉴权。
	APIKey string // 服务商 API Key，请求头使用 Bearer 鉴权
	// BaseURL 是接口根地址，不含 /embeddings。
	BaseURL string // 接口根地址，例如 https://open.bigmodel.cn/api/paas/v4
	// Model 是向量模型名，换模型必须重新生成缓存。
	Model string // Embedding 模型名，例如 embedding-3
	// Dimension 是期望维度，0 表示用模型默认值。
	Dimension int // 期望向量维度；部分模型支持通过 dimensions 参数指定
	// BatchSize 是单次请求的文本条数，0 表示用默认值。
	BatchSize int // 单次请求最多发送多少条文本
	// Timeout 是 HTTP 超时，0 表示用默认值。
	Timeout time.Duration // HTTP 超时；为 0 时使用默认值
}

// EmbeddingClient 保存 Embedding 服务连接信息。
// 字段私有，构造后不可变，天然并发安全（http.Client 本身也是并发安全的）。
type EmbeddingClient struct {
	// apiKey 是鉴权密钥。
	apiKey string
	// baseURL 已去掉末尾斜杠，避免拼出双斜杠。
	baseURL string
	// model 是向量模型名。
	model string
	// dimension 是期望维度，0 表示不校验。
	dimension int
	// batchSize 是分批大小。
	batchSize int
	// http 是带超时的客户端。
	http *http.Client
}

// NewEmbeddingClient 根据配置创建 Embedding 客户端。
// BaseURL 会去掉末尾斜杠，避免拼接出双斜杠；BatchSize 和 Timeout 为空时补默认值。
func NewEmbeddingClient(opt EmbeddingOptions) *EmbeddingClient {
	// 批量大小为 0 或负数时用默认值，避免分批循环出现死循环（步长为 0 会永不前进）。
	batchSize := opt.BatchSize
	if batchSize <= 0 {
		batchSize = defaultEmbeddingBatchSize
	}
	// 超时同理。
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = defaultEmbeddingTimeout
	}

	return &EmbeddingClient{
		// 三项字符串配置都清理空白，防止配置文件里多打的空格导致鉴权失败。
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
	// 三项配置缺一不可。放在循环外检查，避免每个批次都重复判断。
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
	// 一次可以提交多个 chunk，假设总共有 100 个 chunk，每次只提交 16 个。
	for start := 0; start < len(texts); start += c.batchSize {
		// 计算本批次结束位置，最后一批可能不足 batchSize。
		end := start + c.batchSize
		if end > len(texts) {
			end = len(texts)
		}

		// 切出当前批次并调用单次 Embedding 接口。
		batch := texts[start:end]
		vectors, err := c.embedBatch(ctx, batch)
		// 任何一批失败都整体失败：向量缓存必须完整，缺几条就存不了。
		// 错误里带上第几条到第几条，便于定位是哪段文本触发了问题。
		if err != nil {
			return nil, fmt.Errorf("生成第 %d-%d 条向量失败: %w", start+1, end, err)
		}

		// 第三段：校验返回数量。数量不一致会导致 chunk 与向量错位，必须直接失败。
		// 这里宁可报错也不能“凑一下”，因为错位的缓存会让检索结果完全错误，还很难发现。
		if len(vectors) != len(batch) {
			return nil, fmt.Errorf("Embedding 服务返回向量数量 %d，与请求文本数量 %d 不一致", len(vectors), len(batch))
		}
		// 按顺序拼接，保证最终结果和输入 texts 一一对应。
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
	// 用 WithContext 而不是自己起 goroutine 超时，保证取消信号能传到连接层。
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
		// 解析失败时把原始响应前段带出来，否则这种错误几乎无法排查。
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
	// 先按长度开辟切片，再把每个向量放到它声明的下标上，这样顺序天然正确。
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
		// 维度不一致时相似度计算会得到完全错误的结果，所以必须卡死在写入之前。
		if c.dimension > 0 && len(item.Embedding) != c.dimension {
			return nil, fmt.Errorf("Embedding 维度为 %d，与配置 dimension=%d 不一致", len(item.Embedding), c.dimension)
		}
		vectors[item.Index] = item.Embedding
	}

	// 第七段：检查每个请求位置都有向量，避免后续把 nil 向量写入缓存。
	// 服务端少返回一条时，上面按 index 填充会留下空洞，这里把它找出来。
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
	// Model 是向量模型名。
	Model string `json:"model"`
	// Input 是待向量化的文本列表，一次可以传多条。
	Input []string `json:"input"`
	// Dimensions 是期望维度，omitempty 保证为 0 时不发这个字段。
	Dimensions int `json:"dimensions,omitempty"`
}

// embeddingResponse 是 OpenAI 兼容 Embedding 响应体。
type embeddingResponse struct {
	// Data 是向量结果列表，每条带自己的下标。
	Data []struct {
		// Index 是该向量对应的输入文本下标，用于还原顺序。
		Index int `json:"index"`
		// Embedding 是向量本体，浮点数组。
		Embedding []float64 `json:"embedding"`
	} `json:"data"`
	// Error 是业务错误，可能在非 200 时出现。
	Error *struct {
		// Message 是错误描述。
		Message string `json:"message"`
		// Type 是错误类型。
		Type string `json:"type"`
	} `json:"error,omitempty"`
}
