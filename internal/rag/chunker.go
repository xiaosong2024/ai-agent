// Package rag 负责知识库切块、元数据生成和本地缓存。
//
// 切块器只做本地、确定性的文本处理：
//  1. 扫描 knowledge/ 下的 Markdown 文件；
//  2. 解析 Front Matter、标题、FAQ 和门店标识；
//  3. 按章节/段落切分，超长内容再按字符窗口切分；
//  4. 生成 chunk 元数据、内容哈希，并写入 knowledge/.cache/chunks.json。
//
// 这一阶段不调用 Embedding API，也不生成向量；向量缓存会在后续 embed 命令中扩展。
// 把它和向量生成拆开，是因为切块是纯本地运算、可反复重跑，而向量生成要烧 Token。
package rag

import (
	// crypto/sha256 为每个片段算内容哈希，用于判断片段是否变化。
	"crypto/sha256"
	// encoding/hex 把哈希的原始字节转成十六进制字符串。
	"encoding/hex"
	// encoding/json 把切块结果序列化到 chunks.json。
	"encoding/json"
	// fmt 拼接 chunk 的稳定 Key 和错误信息。
	"fmt"
	// os 读取 Markdown、写缓存文件。
	"os"
	// path/filepath 遍历目录、取相对路径和扩展名。
	"path/filepath"
	// regexp 解析 Front Matter、标题和门店 ID。
	"regexp"
	// sort 对文件列表和最终 chunk 排序，保证输出稳定。
	"sort"
	// strings 做换行统一、前缀判断和空白裁剪。
	"strings"
	// unicode/utf8 按 Unicode 字符数统计长度，中文场景不能用字节数。
	"unicode/utf8"
)

const (
	// DefaultKnowledgeDir 是默认知识库目录，相对于运行 go 命令时的项目根目录。
	DefaultKnowledgeDir = "knowledge"

	// DefaultChunkOutPath 是本地切块结果的默认输出路径。
	// .cache 已加入 .gitignore，避免把生成文件提交到仓库。
	DefaultChunkOutPath = "knowledge/.cache/chunks.json"

	// DefaultChunkSize 是单个 chunk 的目标字符数。
	// 这里按 Unicode 字符计数，不是字节数；中文场景下更直观。
	// 500 字大约是一段完整问答的长度，再大就会把多个主题塞进一个片段。
	DefaultChunkSize = 500

	// DefaultChunkOverlap 是相邻 chunk 的重叠字符数。
	// 重叠可以减少句子或表格边界被切断后丢失上下文的问题。
	DefaultChunkOverlap = 80
)

// Chunk 是本地切块器产出的最小检索单元。
// 第一阶段只保存文本和元数据；embedding 字段留给后续 embed 命令填充。
//
// 字段说明：
//   - ID：全局唯一 chunk ID，后续向量缓存可用它做 key；
//   - DocID：来源文档 ID，同一篇 Markdown 的多个 chunk 共享；
//   - StoreID：门店隔离标识，ALL 表示通用资料；
//   - SourceFile：相对 knowledge/ 的来源路径，便于回答时给出处；
//   - ContentHash：chunk 正文的 SHA-256，用于判断内容是否变化；
//   - Metadata：保留 Front Matter 和切块过程中产生的附加元数据。
type Chunk struct {
	// ID 是片段在知识库里的全局编号，1 起、纯数字。
	// 它是模型引用和回填来源用的那个号：切块完成、排序稳定后统一分配，
	// 同一个片段只要知识库不变就永远是同一个编号。
	ID int `json:"id"`
	// Key 是片段的稳定字符串标识，由文档、文件序号和块序号组成。
	// 编号会随知识库重排而变，Key 不会；向量缓存、排查日志都靠它关联。
	Key string `json:"key"`
	// DocID 是来源文档标识，同一篇文档的所有片段共享。
	DocID string `json:"doc_id,omitempty"`
	// StoreID 是门店标识，ALL 表示通用资料。
	StoreID string `json:"store_id"`
	// SourceFile 是相对 knowledge/ 的路径，回答里给用户看的就是它。
	SourceFile string `json:"source_file"`
	// SourceTitle 是文档标题，从一级标题或文件名推断。
	SourceTitle string `json:"source_title,omitempty"`
	// SourceType 是来源类型，例如模拟门店文档，便于区分资料性质。
	SourceType string `json:"source_type,omitempty"`
	// Section 是片段所属的章节标题，帮助模型判断上下文位置。
	Section string `json:"section,omitempty"`
	// Title 与 Section 相同，保留独立字段是为了将来支持更细的标题层级。
	Title string `json:"title,omitempty"`
	// ChunkIndex 是片段在本文档内的顺序，从 0 开始。
	ChunkIndex int `json:"chunk_index"`
	// Content 是片段正文，原样送给模型。
	Content string `json:"content"`
	// ContentHash 是正文的 SHA-256，用来判断内容有没有改过、要不要重算向量。
	ContentHash string `json:"content_hash"`
	// CharCount 是正文字符数（不是字节数），用于观察片段长度是否合理。
	CharCount int `json:"char_count"`
	// Metadata 保留 Front Matter 的其余键值，方便追溯原始资料。
	Metadata map[string]string `json:"metadata,omitempty"`
}

// ChunkFile 是 chunks.json 的文件结构。
// 除了 chunks 列表，还保存切块参数和统计信息，方便后续排查“为什么切成这样”。
type ChunkFile struct {
	// Version 是格式版本，当前为 1。
	Version int `json:"version"`
	// KnowledgeDir 记录切块时扫描的目录。
	KnowledgeDir string `json:"knowledge_dir"`
	// ChunkSize 记录本次使用的目标片段长度。
	ChunkSize int `json:"chunk_size"`
	// Overlap 记录本次使用的重叠长度。
	Overlap int `json:"chunk_overlap"`
	// TotalFiles 是扫描到的文件数。
	TotalFiles int `json:"total_files"`
	// TotalChunks 是产出的片段总数。
	TotalChunks int `json:"total_chunks"`
	// Chunks 是全部片段，按来源文件和序号排好序。
	Chunks []Chunk `json:"chunks"`
}

// ChunkOptions 控制扫描和切块行为。
// 命令行参数和后续 chunk 命令都可以通过这个结构体覆盖默认值。
type ChunkOptions struct {
	// KnowledgeDir 是要扫描的知识库目录。
	KnowledgeDir string
	// OutputPath 是切块结果的写入路径。
	OutputPath string
	// ChunkSize 是单个片段的目标字符数。
	ChunkSize int
	// Overlap 是相邻片段的重叠字符数。
	Overlap int
}

// ChunkSummary 返回本次切块统计，方便命令行输出。
// 它只带计数和路径，不重复携带片段正文，避免把内存和屏幕都撑爆。
type ChunkSummary struct {
	// KnowledgeDir 是扫描目录。
	KnowledgeDir string
	// OutputPath 是输出文件。
	OutputPath string
	// TotalFiles 是文件数。
	TotalFiles int
	// TotalChunks 是片段数。
	TotalChunks int
	// StoreCounts 是按门店分组的片段数，用来确认隔离资料有没有缺失。
	StoreCounts map[string]int
}

var (
	// frontMatterRe 匹配 Markdown 文件开头的 YAML Front Matter：--- ... ---。
	// (?s) 让点号匹配换行，扫描整个文件头。
	frontMatterRe = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n?`)

	// headingRe 匹配 Markdown 标题，捕获标题级别和标题文本。
	headingRe = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)

	// qaRe 匹配“### Q：问题”这种 FAQ 标题，让一个问题尽量独立成块。
	// 同时兼容中文全角冒号和英文冒号。
	qaRe = regexp.MustCompile(`^###\s+Q[：:]\s*(.+?)\s*$`)

	// storeIDRe 从正文或 Front Matter 中识别 STORE_001 / store-001 等门店 ID。
	// 允许两侧带反引号，因为资料里常写成代码样式。
	storeIDRe = regexp.MustCompile(`(?i)(?:store[_-]?id|门店\s*ID)\s*[:：]?\s*` + "`?" + `(STORE[_-]?\d+|store[_-]?\d+)` + "`?")

	// storePathRe 从文件路径或文件名中识别 store_001、store-001 等编号。
	storePathRe = regexp.MustCompile(`(?i)(store)[_-]?(\d+)`)
)

// BuildChunks 扫描 knowledgeDir 下所有 Markdown，切块并写入 outputPath。
//
// 处理流程：
//  1. 补全默认目录、输出路径和切块参数；
//  2. 递归收集 .md 文件，跳过 .cache 等隐藏目录；
//  3. 逐个文件解析、分段、切块并生成元数据；
//  4. 按来源文件和 chunk 序号排序，保证输出稳定；
//  5. 创建输出目录并把 ChunkFile 以缩进 JSON 写入磁盘。
//
// 返回的 ChunkSummary 只用于命令行统计展示，不包含全部 chunk 正文。
func BuildChunks(opt ChunkOptions) (*ChunkSummary, error) {
	// 第一段：补全默认目录、输出路径和切块参数，避免调用方漏传字段。
	if opt.KnowledgeDir == "" {
		opt.KnowledgeDir = DefaultKnowledgeDir
	}
	if opt.OutputPath == "" {
		opt.OutputPath = DefaultChunkOutPath
	}
	// 片段长度必须为正，否则后面所有切分都没有意义。
	if opt.ChunkSize <= 0 {
		opt.ChunkSize = DefaultChunkSize
	}

	// 第二段：校正 overlap 参数。负数没有“重叠”含义，先恢复默认值。
	if opt.Overlap < 0 {
		opt.Overlap = DefaultChunkOverlap
	}
	// 即使用户传入很小的 chunk_size，也要把 overlap 钳制到合法范围。
	// 这里强制 overlap 小于 chunk_size，保证后续 step = size-overlap 至少为 1。
	// 否则窗口原地踏步，会写出无限多个相同片段。
	if opt.Overlap >= opt.ChunkSize {
		opt.Overlap = opt.ChunkSize / 2
	}

	// 第三段：递归收集全部 Markdown 文件，保证后续处理顺序稳定。
	files, err := collectMarkdownFiles(opt.KnowledgeDir)
	if err != nil {
		return nil, err
	}

	// 第四段：逐个文件切块，并汇总所有 chunk 和门店统计。
	// allChunks 保存最终写入 JSON 的数据；storeCounts 只用于命令行展示。
	// 预分配 128 个容量，接近当前知识库的实际片段数量级。
	allChunks := make([]Chunk, 0, 128)
	storeCounts := make(map[string]int)
	for fileIndex, file := range files {
		// fileIndex 从 0 开始，会参与生成 chunk 的 Key，保证跨文件不撞。
		chunks, err := chunkMarkdownFile(file, opt, fileIndex)
		if err != nil {
			return nil, err
		}
		// 用下标遍历而不是拷贝值，避免把整份 Chunk（含正文）复制一遍。
		for i := range chunks {
			allChunks = append(allChunks, chunks[i])
			storeCounts[chunks[i].StoreID]++
		}
	}

	// 第五段：按来源文件和文件内序号排序。排序不是检索必需，但能让 chunks.json 内容稳定，便于 diff、排查和缓存对比。
	sort.Slice(allChunks, func(i, j int) bool {
		if allChunks[i].SourceFile != allChunks[j].SourceFile {
			return allChunks[i].SourceFile < allChunks[j].SourceFile
		}
		return allChunks[i].ChunkIndex < allChunks[j].ChunkIndex
	})

	// 第五段之后：排序稳定后统一分配全局数字编号，1 起连续。
	// 编号按排序后的位置发，知识库不变时同一个片段永远是同一个号，
	// 模型引用和来源回填都用这个号，不再按会话临时编号。
	// 这也是为什么必须先排序再发号：顺序一变，全库编号都会挪位。
	for i := range allChunks {
		allChunks[i].ID = i + 1
	}

	// 第六段：组装 chunks.json 顶层结构，除了 chunk 列表，还保存切块参数和统计信息。
	out := ChunkFile{
		Version:      1,
		KnowledgeDir: opt.KnowledgeDir,
		ChunkSize:    opt.ChunkSize,
		Overlap:      opt.Overlap,
		TotalFiles:   len(files),
		TotalChunks:  len(allChunks),
		Chunks:       allChunks,
	}

	// 第七段：确保输出目录存在，例如 knowledge/.cache；MkdirAll 会幂等创建。
	if err := os.MkdirAll(filepath.Dir(opt.OutputPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建切块输出目录失败: %w", err)
	}

	// 第八段：序列化为缩进 JSON 并写入磁盘。缩进方便人工检查，程序读取时不依赖格式。
	// 缩进会让文件大一些，但换来的是可以直接打开看，排查时很值。
	data, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化 chunks.json 失败: %w", err)
	}
	if err := os.WriteFile(opt.OutputPath, data, 0o644); err != nil {
		return nil, fmt.Errorf("写入 %s 失败: %w", opt.OutputPath, err)
	}

	// 第九段：返回命令行统计摘要，不把全部 chunk 正文复制到摘要中。
	return &ChunkSummary{
		KnowledgeDir: opt.KnowledgeDir,
		OutputPath:   opt.OutputPath,
		TotalFiles:   len(files),
		TotalChunks:  len(allChunks),
		StoreCounts:  storeCounts,
	}, nil
}

// collectMarkdownFiles 递归收集 root 下所有 .md 文件。
//
// 隐藏目录（例如 .cache）会被跳过，避免把生成的 chunks.json 或向量缓存误当成知识库资料。
// 返回的路径按字典序排序，保证不同机器、不同运行次数的输出顺序一致。
func collectMarkdownFiles(root string) ([]string, error) {
	// 结果切片先不预分配：文件数量很少，遍历完再一次排序更简单。
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		// 访问某个子目录失败时立即中断，避免带着不完整的清单继续切块。
		if walkErr != nil {
			return walkErr
		}

		// 目录只用来判断“要不要继续往下走”，本身不是资料。
		if d.IsDir() {
			// 根目录本身即使叫 knowledge 也不跳过；只跳过根目录下面的隐藏目录。
			if strings.HasPrefix(d.Name(), ".") && path != root {
				return filepath.SkipDir
			}
			return nil
		}

		// EqualFold 让 .MD、.md 都能被识别；当前知识库主要使用小写 .md。
		if strings.EqualFold(filepath.Ext(path), ".md") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("扫描 %s 失败: %w", root, err)
	}

	// 排序是为了让后面的 fileIndex 稳定，进而让 chunk Key 稳定。
	sort.Strings(files)
	return files, nil
}

// chunkMarkdownFile 处理单个 Markdown 文件，返回该文件产生的全部 chunk。
//
// 关键步骤：
//  1. 读取文件并统一换行符；
//  2. 解析 Front Matter，分离元数据和正文；
//  3. 计算相对 knowledge/ 的来源路径，统一使用正斜杠；
//  4. 推断 store_id、doc_id、标题和来源类型；
//  5. 按标题/FAQ 分段，再对超长段落做字符窗口切分；
//  6. 为每个 chunk 生成稳定 ID、内容哈希和元数据。
func chunkMarkdownFile(path string, opt ChunkOptions, fileIndex int) ([]Chunk, error) {
	// 第一段：读取单个 Markdown 文件原始内容。
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 %s 失败: %w", path, err)
	}

	// 第二段：统一换行符并解析 Front Matter，把元数据和正文分开。
	// Windows 下可能出现 CRLF；统一成 LF 后，后续切分和哈希更稳定。
	text := normalizeNewlines(string(raw))
	meta, body := parseFrontMatter(text)

	// 第三段：计算相对 knowledge/ 的来源路径，并统一使用正斜杠，方便跨平台和 JSON 展示。
	rel, err := filepath.Rel(opt.KnowledgeDir, path)
	// 算不出相对路径时退回文件名：至少还能定位到是哪份资料。
	if err != nil {
		rel = filepath.Base(path)
	}
	rel = filepath.ToSlash(rel)

	// 第四段：推断文件级元数据。门店 ID 优先使用 Front Matter，其次从正文/文件名推断；都没有时归为 ALL。
	storeID := firstNonEmpty(meta["store_id"], inferStoreID(rel, body))
	// doc_id 缺失时用文件名（去扩展名）兜底，保证每份资料都有文档标识。
	docID := firstNonEmpty(meta["doc_id"], strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	// 标题同理：Front Matter 优先，其次正文一级标题，最后文件名。
	sourceTitle := firstNonEmpty(meta["source_title"], inferTitle(body, filepath.Base(path)))
	// 来源类型通常只在模拟数据目录下才有意义。
	sourceType := meta["source_type"]
	if sourceType == "" && strings.Contains(rel, "06_模拟门店数据") {
		sourceType = "simulated_store_doc"
	}

	// 第五段：先按章节/FAQ 分段，避免一上来就把整篇文档按固定长度切断。
	// 先按语义边界切、再按长度切，是切块的基本顺序：语义优先于长度。
	sections := splitMarkdownSections(body)
	// 本文件内片段序号，从 0 开始，同时参与 Key 生成。
	chunks := make([]Chunk, 0)
	chunkIndex := 0

	// 第六段：遍历每个章节，再对超长章节做字符窗口切分。
	for _, sec := range sections {
		sectionTitle := sec.Title

		// 6.1 构造该章节下所有 chunk 共享的基础元数据。
		// 同一章节切出的多个片段都带同样的元数据，便于回溯到同一处原文。
		baseMeta := map[string]string{
			"doc_id":       docID,
			"source_title": sourceTitle,
			"source_type":  sourceType,
			"section":      sectionTitle,
			"source_file":  rel,
		}

		// 6.2 Front Matter 中未被显式提升为结构体字段的信息，也保留到 metadata。
		// 已提升的那四个跳过，避免同一信息存两份、改一处忘另一处。
		for k, v := range meta {
			if k == "store_id" || k == "doc_id" || k == "source_title" || k == "source_type" {
				continue
			}
			baseMeta[k] = v
		}

		// 6.3 章节内容仍可能很长，因此再做一次带 overlap 的字符窗口切分。
		pieces := splitLongText(sec.Content, opt.ChunkSize, opt.Overlap)
		for _, piece := range pieces {
			// 去掉首尾空白；空片段不生成 chunk。
			// 空片段进了知识库只会污染检索结果，还白占一个编号。
			piece = strings.TrimSpace(piece)
			if piece == "" {
				continue
			}

			// 6.4 计算正文哈希，后续可用于判断 chunk 内容是否变化。
			contentHash := sha256Hex(piece)

			// 6.5 生成稳定字符串标识。Key 同时包含 doc、文件序号和 chunk 序号，避免不同文件同名 doc_id 时冲突。
			// 数字编号 ID 不在这里定：它要等全部文件切完、排序稳定后统一分配。
			key := fmt.Sprintf("%s-f%03d-c%04d", sanitizeID(docID), fileIndex+1, chunkIndex+1)

			// 6.6 组装 chunk 结构体，保存正文、来源、门店、章节、序号和元数据。
			// 注意 omitempty 的字段（Section、SourceType）可能为空，不影响检索。
			chunks = append(chunks, Chunk{
				Key:         key,
				DocID:       docID,
				StoreID:     storeID,
				SourceFile:  rel,
				SourceTitle: sourceTitle,
				SourceType:  sourceType,
				Section:     sectionTitle,
				Title:       sectionTitle,
				ChunkIndex:  chunkIndex,
				Content:     piece,
				ContentHash: contentHash,
				// RuneCount 而不是 len：中文字符按字节算会大 3 倍，长度判断就失真了。
				CharCount: utf8.RuneCountInString(piece),
				Metadata:  baseMeta,
			})
			chunkIndex++
		}
	}
	return chunks, nil
}

// markdownSection 表示按 Markdown 标题切出的一个章节。
// Title 为空时表示文档开头、尚未遇到标题的内容。
type markdownSection struct {
	// Title 是章节标题，可能为空。
	Title string
	// Content 是章节正文，已去掉首尾空白。
	Content string
}

// splitMarkdownSections 按 Markdown 标题和 FAQ 问题切分正文。
//
// 设计目标：
//   - 普通标题会开启一个新章节；
//   - “### Q：...” 也会开启新章节，让 FAQ 问题和答案尽量在同一个 chunk 中；
//   - 标题之前的内容不会丢失，会作为 Title 为空的章节保留；
//   - 空章节不写入结果，避免产生无意义 chunk。
func splitMarkdownSections(body string) []markdownSection {
	// 先按行拆开，逐行判断是不是标题。
	lines := strings.Split(body, "\n")
	// 预分配结果切片，章节数量与标题数量同量级。
	sections := make([]markdownSection, 0)
	// currentTitle / currentLines 是“正在累积”的章节：遇到下一个标题时才落盘。
	currentTitle := ""
	currentLines := make([]string, 0)

	// flush 把当前累积的行合并成一个章节；空内容直接跳过。
	// 用闭包是因为这个动作在循环里要被调用两次（遇到标题时、循环结束时）。
	flush := func() {
		content := strings.TrimSpace(strings.Join(currentLines, "\n"))
		// 只有标题没有内容的章节不产出片段，否则会得到一堆空块。
		if content == "" {
			return
		}
		sections = append(sections, markdownSection{Title: currentTitle, Content: content})
		// 重置累积状态，为下一章节做准备（复用底层数组，省一次分配）。
		currentLines = make([]string, 0)
	}

	for _, line := range lines {
		// 普通标题（# 到 ######）：先落盘上一章节，再切换标题。
		if m := headingRe.FindStringSubmatch(line); m != nil {
			flush()
			currentTitle = strings.TrimSpace(m[2])
			continue
		}
		// FAQ 标题也作为章节边界；当前 Q 行本身要保留在新章节内容里。
		// 这就是为什么这条分支在 append 之前先 flush，再把本行追加进去。
		if qaRe.MatchString(line) {
			flush()
			currentTitle = strings.TrimSpace(qaRe.FindStringSubmatch(line)[1])
			currentLines = append(currentLines, line)
			continue
		}
		// 其余行累积到当前章节。
		currentLines = append(currentLines, line)
	}
	// 循环结束，最后一个章节还没落盘。
	flush()

	// 极端情况下正文没有任何标题，也至少返回一个章节。
	// 否则整篇文档会一个片段都不产出，静默丢资料。
	if len(sections) == 0 {
		sections = append(sections, markdownSection{Title: "", Content: strings.TrimSpace(body)})
	}
	return sections
}

// splitLongText 把超过 size 字符的文本切成多个 chunk。
//
// 切分策略：
//  1. 短文本直接返回，不做多余处理；
//  2. 优先按行/段落单元累积，尽量保留 Markdown 表格、列表和段落结构；
//  3. 如果单个单元本身超过 size，则退化为按 rune 窗口硬切；
//  4. overlap 用于相邻窗口重叠，降低上下文被边界截断的影响。
//
// 注意：size 和 overlap 都按 Unicode 字符数计算，不按 UTF-8 字节数计算。
func splitLongText(text string, size, overlap int) []string {
	text = strings.TrimSpace(text)
	// 空文本不产出片段。
	if text == "" {
		return nil
	}
	// 转成 rune 切片再比较长度，避免把中文按 3 字节算。
	runes := []rune(text)
	// 长度没超标就直接整体返回，这是最常见的情况，省掉后面所有切分开销。
	if len(runes) <= size {
		return []string{text}
	}

	// 优先按段落/行边界切，避免把表格和句子硬切断。
	units := splitTextUnits(text)
	// 结果切片先不预分配：片段数量不好预估。
	pieces := make([]string, 0)
	// current 是正在累积的窗口，currentLen 记录它已装了多少字符。
	var current strings.Builder
	currentLen := 0

	// flushCurrent 保存当前累积窗口，并清空 builder，准备下一个 chunk。
	flushCurrent := func() {
		if strings.TrimSpace(current.String()) != "" {
			pieces = append(pieces, strings.TrimSpace(current.String()))
		}
		// Reset 复用内部缓冲，比新建一个 Builder 省分配。
		current.Reset()
		currentLen = 0
	}

	for _, unit := range units {
		unitLen := utf8.RuneCountInString(unit)

		// 单行/单段已经超过窗口：先保存已有内容，再对这个超长单元做滑动窗口切分。
		// 典型场景是整段没有换行的长条款。
		if unitLen > size {
			flushCurrent()

			// step 是每次窗口向前移动的距离；size-overlap 必须为正，否则会原地循环。
			step := size - overlap
			if step <= 0 {
				step = 1
			}
			// 从 start 到 end 取一个窗口，end 到尾部时截断。
			runes := []rune(unit)
			for start := 0; start < unitLen; start += step {
				end := start + size
				// 最后一段可能不足 size，要截断到实际长度。
				if end > unitLen {
					end = unitLen
				}
				pieces = append(pieces, strings.TrimSpace(string(runes[start:end])))
				// 已经取到末尾就退出，否则会再产出一个几乎全重复的尾巴。
				if end == unitLen {
					break
				}
			}
			continue
		}

		// 当前窗口再加入这个单元就会超长，而且当前窗口已有内容时，先落盘当前窗口。
		// 先判断 currentLen > 0，是为了避免“单个单元刚好等于 size”时产出空片段。
		if currentLen+unitLen > size && currentLen > 0 {
			flushCurrent()
		}
		current.WriteString(unit)
		currentLen += unitLen
	}
	// 收尾：最后一个窗口也要落盘。
	flushCurrent()
	return pieces
}

// splitTextUnits 按行切分文本，并保留每行末尾的换行符。
// 保留换行是为了后续重新拼接时尽量维持 Markdown 表格、列表和段落格式。
func splitTextUnits(text string) []string {
	// (?s) 让 . 可以匹配换行；非贪婪匹配到第一个 \n，从而逐行返回。
	parts := regexp.MustCompile(`(?s)(.*?\n)`).FindAllString(text, -1)
	// 一行都没有换行时（比如整段无换行的长条款），整段当成一个单元。
	if len(parts) == 0 {
		return []string{text}
	}
	return parts
}

// parseFrontMatter 解析文件开头的 YAML Front Matter。
//
// 返回值：
//   - meta：解析出的键值对；
//   - body：去掉 Front Matter 后的 Markdown 正文。
//
// 当前只支持简单的 key: value 形式，足以覆盖知识库资料；复杂 YAML 后续可引入专门解析库。
func parseFrontMatter(text string) (map[string]string, string) {
	// 即使没有 Front Matter 也返回空表而不是 nil，调用方可以安全地取值。
	meta := make(map[string]string)
	m := frontMatterRe.FindStringSubmatch(text)
	// 没有 Front Matter：元数据为空，整篇都是正文。
	if m == nil {
		return meta, text
	}

	// m[1] 是 --- 包围的中间部分，逐行解析 key: value。
	for _, rawLine := range strings.Split(m[1], "\n") {
		line := strings.TrimSpace(rawLine)
		// 空行和 YAML 注释行跳过。
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		// Cut 按第一个冒号切开，值里再出现冒号也不会切错。
		key, value, ok := strings.Cut(line, ":")
		// 没有冒号的行不符合 key: value 形式，直接忽略。
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		// 去掉值两侧的引号：YAML 里常见的 "xxx" 和 'xxx' 都要还原成裸值。
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		meta[key] = value
	}

	// m[0] 是完整匹配的 Front Matter 文本；剩余部分才是正文。
	// 再把开头残留的换行去掉，避免正文第一段前多出空行。
	return meta, strings.TrimLeft(text[len(m[0]):], "\r\n")
}

// inferStoreID 按优先级推断 chunk 所属门店：
// 正文/Front Matter 中的 store_id → 文件名中的 store 编号 → 已知模拟门店路径 → ALL。
func inferStoreID(relPath, body string) string {
	// 第一优先：资料正文里明确写了 store_id。
	if m := storeIDRe.FindStringSubmatch(body); len(m) >= 2 {
		return normalizeStoreID(m[1])
	}

	// 第二优先：文件名里带 store_001 这类编号。
	base := filepath.Base(relPath)
	if m := storePathRe.FindStringSubmatch(strings.ToLower(base)); len(m) >= 3 {
		return "STORE_" + m[2]
	}

	// 这两个判断是为了兼容当前模拟门店目录和文件名；后续资料增多后可改为更通用的规则。
	if strings.Contains(strings.ToLower(relPath), "store_001") {
		return "STORE_001"
	}
	if strings.Contains(strings.ToLower(relPath), "store_002") {
		return "STORE_002"
	}
	// 都推断不出来就归为通用资料，任何门店都能查到。
	return "ALL"
}

// normalizeStoreID 把不同写法统一成 STORE_001 形式。
// 例如 store-001、STORE001 都会归一化为 STORE_001；ALL 等通用值保持不变。
func normalizeStoreID(v string) string {
	v = strings.ToUpper(strings.TrimSpace(v))
	// 统一分隔符：后续比较时不会因为连字符和下划线不同而漏配。
	v = strings.ReplaceAll(v, "-", "_")
	// 已经是标准形式就直接返回。
	if strings.HasPrefix(v, "STORE_") {
		return v
	}
	// STORE001 这种缺下划线的写法补上下划线。
	if strings.HasPrefix(v, "STORE") {
		return "STORE_" + strings.TrimPrefix(v, "STORE")
	}
	// 其他值（例如 ALL）原样返回。
	return v
}

// inferTitle 从正文第一个一级标题推断来源标题；没有一级标题时使用文件名。
func inferTitle(body, fallback string) string {
	for _, line := range strings.Split(body, "\n") {
		// 只看一级标题（#），因为文档主标题一般就是它。
		if m := headingRe.FindStringSubmatch(line); m != nil && m[1] == "#" {
			return strings.TrimSpace(m[2])
		}
	}
	// 没有一级标题就用文件名去掉扩展名，比空标题更可读。
	return strings.TrimSuffix(fallback, filepath.Ext(fallback))
}

// sanitizeID 把 doc_id 或文件名转换成适合放进 chunk ID 的小写 slug。
// 非字母数字字符统一替换为连字符；为空时使用 doc 作为兜底。
func sanitizeID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	// 中文和符号都会变成连字符，保证 Key 只含 ASCII，日志和 URL 都好处理。
	s = regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(s, "-")
	// 去掉首尾可能残留的连字符。
	s = strings.Trim(s, "-")
	// 全是中文等非 ASCII 时会被清空，这里兜底成 doc。
	if s == "" {
		s = "doc"
	}
	return s
}

// sha256Hex 返回文本内容的 SHA-256 十六进制摘要。
// 后续可用于判断 chunk 正文是否变化，从而只重新生成变化部分的 Embedding。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	// sum 是定长数组，切片后转成十六进制字符串。
	return hex.EncodeToString(sum[:])
}

// firstNonEmpty 返回第一个去除首尾空白后非空的值。
// 常用于“Front Matter 优先，文件名/正文推断兜底”的取值场景。
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	// 全都为空时返回空字符串，而不是报错：元数据缺失不该阻断切块。
	return ""
}

// normalizeNewlines 把 CRLF 和单独 CR 统一成 LF。
// 统一换行符可以让跨平台生成的 chunk 内容和哈希保持一致。
func normalizeNewlines(s string) string {
	// 必须先替换 \r\n，否则先替换 \r 会把 CRLF 拆成两个换行。
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}
