// Package config 负责从 JSON 文件加载运行时配置。
//
// 配置分成三块：对话模型（deepseek）、向量模型（embedding）、HTTP 服务（server）。
// 三块的生命周期不同，所以提供两个入口：Load 强制校验对话模型（主服务要用），
// LoadConfig 只解析不校验（embed 命令只需要向量模型那一段）。
package config

import (
	// encoding/json 负责把文件字节反序列化成结构体。
	"encoding/json"
	// fmt 用于包装带上下文的错误信息，指出是哪个文件、哪一步失败。
	"fmt"
	// os 负责一次性读取配置文件。
	"os"
)

// DefaultPath 是默认配置文件路径，相对于「运行命令时的当前工作目录」。
// 因此需要在项目根目录执行 go run ./cmd/agent，才能找到 configs/config.json。
const DefaultPath = "configs/config.json"

// Config 对应整个配置文件的根对象。
// 三个字段各自对应一段配置，缺整段时会退化成零值，由使用方按场景校验。
type Config struct {
	// DeepSeek 是对话模型配置，主服务和命令行 Agent 都依赖它。
	DeepSeek DeepSeek `json:"deepseek"`
	// Embedding 是向量模型配置，只有知识库检索和 embed 命令用到。
	Embedding Embedding `json:"embedding"`
	// Server 是 HTTP 服务的监听与鉴权配置，只有 cmd/server 用到。
	Server Server `json:"server"`
}

// DefaultServerAddr 是 HTTP 服务未配置监听地址时的默认值。
// 监听所有网卡的 8080 端口，本地测试和容器部署都比较通用。
const DefaultServerAddr = ":8080"

// Server 对应配置里的 server 字段。
//
// APIKey 是留给对外接口的鉴权密钥：调用方通过请求头带上它。
// 当前阶段只读取不校验，按计划由后续的鉴权中间件接管。
type Server struct {
	// Addr 是监听地址，格式是“主机:端口”，省略主机表示监听所有网卡。
	Addr string `json:"addr"` // 监听地址，例如 :8080
	// APIKey 是对外接口的鉴权密钥，目前预留给后续中间件使用。
	APIKey string `json:"api_key"` // 对外接口鉴权密钥，预留
}

// DeepSeek 对应配置里的 deepseek 字段。
// json tag 必须和 configs/config.json 里的键名一致，否则 Unmarshal 后会是空字符串。
type DeepSeek struct {
	// APIKey 是接口鉴权密钥，缺了会 401，所以 Load 会强制校验它。
	APIKey string `json:"api_key"` // DeepSeek 接口鉴权密钥
	// BaseURL 是接口根地址，不含具体路径，客户端会自己拼 /chat/completions。
	BaseURL string `json:"base_url"` // 接口根地址，不含 /chat/completions
	// Model 是模型名，换模型只需要改这里，代码不用动。
	Model string `json:"model"` // 模型名，例如 deepseek-flash
}

// Embedding 对应配置里的 embedding 字段。
//
// 第一版使用 OpenAI 兼容的 /embeddings 接口。
// 不同服务商的 BaseURL、Model、Dimension 可能不同，因此全部从配置文件读取。
type Embedding struct {
	// APIKey 是向量服务的密钥，允许和对话模型用不同的服务商，所以单独配置。
	APIKey string `json:"api_key"` // Embedding 服务 API Key；可以与 DeepSeek Key 不同
	// BaseURL 是向量服务根地址，不含 /embeddings。
	BaseURL string `json:"base_url"` // 接口根地址，不含 /embeddings
	// Model 是向量模型名，切换模型会让已有向量缓存失效，需要重新生成。
	Model string `json:"model"` // 模型名，例如 embedding-3
	// Dimension 是期望向量维度，0 表示用模型默认维度。
	Dimension int `json:"dimension"` // 期望向量维度；0 表示使用模型默认维度
	// BatchSize 是单次请求提交的文本条数，0 表示由客户端使用默认值。
	BatchSize int `json:"batch_size"` // 单次请求文本数量；0 时由客户端使用默认值
}

// Load 读取并解析配置文件，同时校验 DeepSeek 配置。
//
// 主服务和第一周 Agent 闭环依赖 DeepSeek，因此继续保留强制校验。
// 如果只是执行 embed 命令，可使用 LoadConfig 只解析配置，再单独校验 embedding 段。
func Load(path string) (*Config, error) {
	// 第一段：先复用基础解析逻辑，读取并反序列化 JSON。
	// 文件不存在、权限不足、JSON 格式错误都在这一步暴露。
	cfg, err := LoadConfig(path)
	if err != nil {
		return nil, err
	}

	// 第二段：主服务和第一周 Agent 闭环依赖 DeepSeek，因此强制校验 DeepSeek Key。
	// 没有密钥后续请求一定 401，尽早失败，避免把问题推到 HTTP 层。
	// 注意这里只校验 Key，BaseURL 和 Model 为空也会在请求时炸，但那时错误信息不如这里清楚。
	if cfg.DeepSeek.APIKey == "" {
		return nil, fmt.Errorf("配置文件缺少 deepseek.api_key")
	}

	return cfg, nil
}

// LoadConfig 只读取并解析配置文件，不强制校验某一个服务的密钥。
// path 为空时使用 DefaultPath。
//
// 这个入口是给“只用到某一段配置”的场景准备的，比如 embed 命令不需要对话模型的 key。
func LoadConfig(path string) (*Config, error) {
	// 第一段：未指定路径时使用项目默认配置文件。
	if path == "" {
		path = DefaultPath
	}

	// 第二段：一次性读入文件内容。文件不存在、没权限都会在这里失败。
	// 配置体积很小，整文件读入比流式解析简单，也不会带来明显开销。
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取配置文件 %s 失败: %w", path, err)
	}

	// 第三段：把 JSON 字节反序列化成结构体。格式错误（缺逗号、类型不对等）会失败。
	// 未知字段会被静默忽略，所以配置文件里多写字段不会报错，只是不起作用。
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("解析配置文件 %s 失败: %w", path, err)
	}

	// 第四段：只返回解析结果，不强制校验某个服务的密钥；具体校验由调用方按场景处理。
	return &cfg, nil
}
