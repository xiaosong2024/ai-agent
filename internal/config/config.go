// Package config 负责从 JSON 文件加载运行时配置（目前主要是 DeepSeek 相关项）。
package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// DefaultPath 是默认配置文件路径，相对于「运行命令时的当前工作目录」。
// 因此需要在项目根目录执行 go run ./cmd/agent，才能找到 configs/config.json。
const DefaultPath = "configs/config.json"

// Config 对应整个配置文件的根对象。
type Config struct {
	DeepSeek  DeepSeek  `json:"deepseek"`
	Embedding Embedding `json:"embedding"`
	Server    Server    `json:"server"`
}

// DefaultServerAddr 是 HTTP 服务未配置监听地址时的默认值。
const DefaultServerAddr = ":8080"

// Server 对应配置里的 server 字段。
//
// APIKey 是留给对外接口的鉴权密钥：调用方通过请求头带上它。
// 当前阶段只读取不校验，按计划由后续的鉴权中间件接管。
type Server struct {
	Addr   string `json:"addr"`    // 监听地址，例如 :8080
	APIKey string `json:"api_key"` // 对外接口鉴权密钥，预留
}

// DeepSeek 对应配置里的 deepseek 字段。
// json tag 必须和 configs/config.json 里的键名一致，否则 Unmarshal 后会是空字符串。
type DeepSeek struct {
	APIKey  string `json:"api_key"`  // DeepSeek 接口鉴权密钥
	BaseURL string `json:"base_url"` // 接口根地址，不含 /chat/completions
	Model   string `json:"model"`    // 模型名，例如 deepseek-flash
}

// Embedding 对应配置里的 embedding 字段。
//
// 第一版使用 OpenAI 兼容的 /embeddings 接口。
// 不同服务商的 BaseURL、Model、Dimension 可能不同，因此全部从配置文件读取。
type Embedding struct {
	APIKey    string `json:"api_key"`    // Embedding 服务 API Key；可以与 DeepSeek Key 不同
	BaseURL   string `json:"base_url"`   // 接口根地址，不含 /embeddings
	Model     string `json:"model"`      // 模型名，例如 embedding-3
	Dimension int    `json:"dimension"`  // 期望向量维度；0 表示使用模型默认维度
	BatchSize int    `json:"batch_size"` // 单次请求文本数量；0 时由客户端使用默认值
}

// Load 读取并解析配置文件，同时校验 DeepSeek 配置。
//
// 主服务和第一周 Agent 闭环依赖 DeepSeek，因此继续保留强制校验。
// 如果只是执行 embed 命令，可使用 LoadConfig 只解析配置，再单独校验 embedding 段。
func Load(path string) (*Config, error) {
	// 第一段：先复用基础解析逻辑，读取并反序列化 JSON。
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}

	// 第二段：主服务和第一周 Agent 闭环依赖 DeepSeek，因此强制校验 DeepSeek Key。
	// 没有密钥后续请求一定 401，尽早失败，避免把问题推到 HTTP 层。
	if cfg.DeepSeek.APIKey == "" {
		return nil, fmt.Errorf("配置文件缺少 deepseek.api_key")
	}

	return cfg, nil
}

// LoadConfig 只读取并解析配置文件，不强制校验某一个服务的密钥。
// path 为空时使用 DefaultPath。
func LoadConfig(path string) (*Config, error) {
	// 第一段：未指定路径时使用项目默认配置文件。
	if path == "" {
		path = DefaultPath
	}

	// 第二段：一次性读入文件内容。文件不存在、没权限都会在这里失败。
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}

	// 第三段：把 JSON 字节反序列化成结构体。格式错误（缺逗号、类型不对等）会失败。
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}

	// 第四段：只返回解析结果，不强制校验某个服务的密钥；具体校验由调用方按场景处理。
	return &cfg, nil
}
