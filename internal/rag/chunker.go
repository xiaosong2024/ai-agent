// Package rag 负责知识库切块、元数据生成和本地缓存。
//
// 切块器只做本地、确定性的文本处理：
//  1. 扫描 knowledge/ 下的 Markdown 文件；
//  2. 解析 Front Matter、标题、FAQ 和门店标识；
//  3. 按章节/段落切分，超长内容再按字符窗口切分；
//  4. 生成 chunk 元数据、内容哈希，并写入 knowledge/.cache/chunks.json。
//
// 这一阶段不调用 Embedding API，也不生成向量；向量缓存会在后续 embed 命令中扩展。
package rag

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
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
	Key         string            `json:"key"`
	DocID       string            `json:"doc_id,omitempty"`
	StoreID     string            `json:"store_id"`
	SourceFile  string            `json:"source_file"`
	SourceTitle string            `json:"source_title,omitempty"`
	SourceType  string            `json:"source_type,omitempty"`
	Section     string            `json:"section,omitempty"`
	Title       string            `json:"title,omitempty"`
	ChunkIndex  int               `json:"chunk_index"`
	Content     string            `json:"content"`
	ContentHash string            `json:"content_hash"`
	CharCount   int               `json:"char_count"`
	Metadata    map[string]string `json:"metadata,omitempty"`
}

// ChunkFile 是 chunks.json 的文件结构。
// 除了 chunks 列表，还保存切块参数和统计信息，方便后续排查“为什么切成这样”。
type ChunkFile struct {
	Version      int     `json:"version"`
	KnowledgeDir string  `json:"knowledge_dir"`
	ChunkSize    int     `json:"chunk_size"`
	Overlap      int     `json:"chunk_overlap"`
	TotalFiles   int     `json:"total_files"`
	TotalChunks  int     `json:"total_chunks"`
	Chunks       []Chunk `json:"chunks"`
}

// ChunkOptions 控制扫描和切块行为。
// 命令行参数和后续 chunk 命令都可以通过这个结构体覆盖默认值。
type ChunkOptions struct {
	KnowledgeDir string
	OutputPath   string
	ChunkSize    int
	Overlap      int
}

// ChunkSummary 返回本次切块统计，方便命令行输出。
type ChunkSummary struct {
	KnowledgeDir string
	OutputPath   string
	TotalFiles   int
	TotalChunks  int
	StoreCounts  map[string]int
}

var (
	// frontMatterRe 匹配 Markdown 文件开头的 YAML Front Matter：--- ... ---。
	frontMatterRe = regexp.MustCompile(`(?s)^---\r?\n(.*?)\r?\n---\r?\n?`)

	// headingRe 匹配 Markdown 标题，捕获标题级别和标题文本。
	headingRe = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)

	// qaRe 匹配“### Q：问题”这种 FAQ 标题，让一个问题尽量独立成块。
	qaRe = regexp.MustCompile(`^###\s+Q[：:]\s*(.+?)\s*$`)

	// storeIDRe 从正文或 Front Matter 中识别 STORE_001 / store-001 等门店 ID。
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
	if opt.ChunkSize <= 0 {
		opt.ChunkSize = DefaultChunkSize
	}

	// 第二段：校正 overlap 参数。负数没有“重叠”含义，先恢复默认值。
	if opt.Overlap < 0 {
		opt.Overlap = DefaultChunkOverlap
	}
	// 即使用户传入很小的 chunk_size，也要把 overlap 钳制到合法范围。
	// 这里强制 overlap 小于 chunk_size，保证后续 step = size-overlap 至少为 1。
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
	allChunks := make([]Chunk, 0, 128)
	storeCounts := make(map[string]int)
	for fileIndex, file := range files {
		chunks, err := chunkMarkdownFile(file, opt, fileIndex)
		if err != nil {
			return nil, err
		}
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
	var files []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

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
	if err != nil {
		rel = filepath.Base(path)
	}
	rel = filepath.ToSlash(rel)

	// 第四段：推断文件级元数据。门店 ID 优先使用 Front Matter，其次从正文/文件名推断；都没有时归为 ALL。
	storeID := firstNonEmpty(meta["store_id"], inferStoreID(rel, body))
	docID := firstNonEmpty(meta["doc_id"], strings.TrimSuffix(filepath.Base(path), filepath.Ext(path)))
	sourceTitle := firstNonEmpty(meta["source_title"], inferTitle(body, filepath.Base(path)))
	sourceType := meta["source_type"]
	if sourceType == "" && strings.Contains(rel, "06_模拟门店数据") {
		sourceType = "simulated_store_doc"
	}

	// 第五段：先按章节/FAQ 分段，避免一上来就把整篇文档按固定长度切断。
	sections := splitMarkdownSections(body)
	chunks := make([]Chunk, 0)
	chunkIndex := 0

	// 第六段：遍历每个章节，再对超长章节做字符窗口切分。
	for _, sec := range sections {
		sectionTitle := sec.Title

		// 6.1 构造该章节下所有 chunk 共享的基础元数据。
		baseMeta := map[string]string{
			"doc_id":       docID,
			"source_title": sourceTitle,
			"source_type":  sourceType,
			"section":      sectionTitle,
			"source_file":  rel,
		}

		// 6.2 Front Matter 中未被显式提升为结构体字段的信息，也保留到 metadata。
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
				CharCount:   utf8.RuneCountInString(piece),
				Metadata:    baseMeta,
			})
			chunkIndex++
		}
	}
	return chunks, nil
}

// markdownSection 表示按 Markdown 标题切出的一个章节。
// Title 为空时表示文档开头、尚未遇到标题的内容。
type markdownSection struct {
	Title   string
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
	lines := strings.Split(body, "\n")
	sections := make([]markdownSection, 0)
	currentTitle := ""
	currentLines := make([]string, 0)

	// flush 把当前累积的行合并成一个章节；空内容直接跳过。
	flush := func() {
		content := strings.TrimSpace(strings.Join(currentLines, "\n"))
		if content == "" {
			return
		}
		sections = append(sections, markdownSection{Title: currentTitle, Content: content})
		currentLines = make([]string, 0)
	}

	for _, line := range lines {
		if m := headingRe.FindStringSubmatch(line); m != nil {
			// 遇到新标题：先保存上一章节，再切换标题。
			flush()
			currentTitle = strings.TrimSpace(m[2])
			continue
		}
		if qaRe.MatchString(line) {
			// FAQ 标题也作为章节边界；当前 Q 行本身要保留在新章节内容里。
			flush()
			currentTitle = strings.TrimSpace(qaRe.FindStringSubmatch(line)[1])
			currentLines = append(currentLines, line)
			continue
		}
		currentLines = append(currentLines, line)
	}
	flush()

	// 极端情况下正文没有任何标题，也至少返回一个章节。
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
	if text == "" {
		return nil
	}
	runes := []rune(text)
	if len(runes) <= size {
		return []string{text}
	}

	// 优先按段落/行边界切，避免把表格和句子硬切断。
	units := splitTextUnits(text)
	pieces := make([]string, 0)
	var current strings.Builder
	currentLen := 0

	// flushCurrent 保存当前累积窗口，并清空 builder，准备下一个 chunk。
	flushCurrent := func() {
		if strings.TrimSpace(current.String()) != "" {
			pieces = append(pieces, strings.TrimSpace(current.String()))
		}
		current.Reset()
		currentLen = 0
	}

	for _, unit := range units {
		unitLen := utf8.RuneCountInString(unit)

		// 单行/单段已经超过窗口：先保存已有内容，再对这个超长单元做滑动窗口切分。
		if unitLen > size {
			flushCurrent()

			// step 是每次窗口向前移动的距离；size-overlap 必须为正，否则会原地循环。
			step := size - overlap
			if step <= 0 {
				step = 1
			}
			runes := []rune(unit)
			for start := 0; start < unitLen; start += step {
				end := start + size
				if end > unitLen {
					end = unitLen
				}
				pieces = append(pieces, strings.TrimSpace(string(runes[start:end])))
				if end == unitLen {
					break
				}
			}
			continue
		}

		// 当前窗口再加入这个单元就会超长，而且当前窗口已有内容时，先落盘当前窗口。
		if currentLen+unitLen > size && currentLen > 0 {
			flushCurrent()
		}
		current.WriteString(unit)
		currentLen += unitLen
	}
	flushCurrent()
	return pieces
}

// splitTextUnits 按行切分文本，并保留每行末尾的换行符。
// 保留换行是为了后续重新拼接时尽量维持 Markdown 表格、列表和段落格式。
func splitTextUnits(text string) []string {
	// (?s) 让 . 可以匹配换行；非贪婪匹配到第一个 \n，从而逐行返回。
	parts := regexp.MustCompile(`(?s)(.*?\n)`).FindAllString(text, -1)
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
	meta := make(map[string]string)
	m := frontMatterRe.FindStringSubmatch(text)
	if m == nil {
		return meta, text
	}

	for _, rawLine := range strings.Split(m[1], "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.Trim(strings.TrimSpace(value), `"'`)
		meta[key] = value
	}

	// m[0] 是完整匹配的 Front Matter 文本；剩余部分才是正文。
	return meta, strings.TrimLeft(text[len(m[0]):], "\r\n")
}

// inferStoreID 按优先级推断 chunk 所属门店：
// 正文/Front Matter 中的 store_id → 文件名中的 store 编号 → 已知模拟门店路径 → ALL。
func inferStoreID(relPath, body string) string {
	if m := storeIDRe.FindStringSubmatch(body); len(m) >= 2 {
		return normalizeStoreID(m[1])
	}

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
	return "ALL"
}

// normalizeStoreID 把不同写法统一成 STORE_001 形式。
// 例如 store-001、STORE001 都会归一化为 STORE_001；ALL 等通用值保持不变。
func normalizeStoreID(v string) string {
	v = strings.ToUpper(strings.TrimSpace(v))
	v = strings.ReplaceAll(v, "-", "_")
	if strings.HasPrefix(v, "STORE_") {
		return v
	}
	if strings.HasPrefix(v, "STORE") {
		return "STORE_" + strings.TrimPrefix(v, "STORE")
	}
	return v
}

// inferTitle 从正文第一个一级标题推断来源标题；没有一级标题时使用文件名。
func inferTitle(body, fallback string) string {
	for _, line := range strings.Split(body, "\n") {
		if m := headingRe.FindStringSubmatch(line); m != nil && m[1] == "#" {
			return strings.TrimSpace(m[2])
		}
	}
	return strings.TrimSuffix(fallback, filepath.Ext(fallback))
}

// sanitizeID 把 doc_id 或文件名转换成适合放进 chunk ID 的小写 slug。
// 非字母数字字符统一替换为连字符；为空时使用 doc 作为兜底。
func sanitizeID(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(s, "-")
	s = strings.Trim(s, "-")
	if s == "" {
		s = "doc"
	}
	return s
}

// sha256Hex 返回文本内容的 SHA-256 十六进制摘要。
// 后续可用于判断 chunk 正文是否变化，从而只重新生成变化部分的 Embedding。
func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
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
	return ""
}

// normalizeNewlines 把 CRLF 和单独 CR 统一成 LF。
// 统一换行符可以让跨平台生成的 chunk 内容和哈希保持一致。
func normalizeNewlines(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return s
}
