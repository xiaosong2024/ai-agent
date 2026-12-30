package db

import (
	// encoding/json 负责序列化和反序列化文件内容。
	"encoding/json"
	// errors 用于判断“文件不存在”这种正常情况。
	"errors"
	// fmt 包装带上下文的读写错误。
	"fmt"
	// os 负责读写文件和创建目录。
	"os"
	// path/filepath 从路径中取出目录部分，必要时自动创建。
	"path/filepath"
	// sort 用于按创建时间排序退款申请。
	"sort"
	// sync 提供读写锁，保护同一个文件的并发访问。
	"sync"
)

// JSONStore 是通用的本地 JSON 文件存储。
//
// 它只负责把任意可序列化数据读写到文件，并通过互斥锁保护并发访问。
// 具体数据如何校验、如何更新，由上层 Repository 决定。
// 这样泛化的好处是两个不同的数据文件（会话、退款）能共用同一套可靠的读写逻辑。
type JSONStore struct {
	// mu 保护文件读写。持锁时间是整个读写过程，所以同一文件的操作天然串行。
	mu sync.RWMutex
	// filePath 是目标文件路径，构造后不再变化。
	filePath string
}

// NewJSONStore 创建一个 JSON 文件存储。
// 路径为空时退回退款默认路径，避免调用方漏传导致写到项目根目录。
func NewJSONStore(filePath string) *JSONStore {
	if filePath == "" {
		filePath = DefaultRefundStorePath
	}
	return &JSONStore{filePath: filePath}
}

// Read 读取文件中的 JSON 数据。
// 文件不存在或内容为空时，调用方可以通过 defaultData 提供初始值。
//
// 用初始化数据而不是报错，是为了让“第一次运行”这个正常场景不需要额外分支。
func (s *JSONStore) Read(defaultData any, target any) error {
	// 空存储无法读取。
	if s == nil {
		return ErrStoreNil
	}

	// 只读操作，用读锁，允许并发读取同一文件。
	s.mu.RLock()
	defer s.mu.RUnlock()

	// 一次性读入整个文件。数据量小，简单直接。
	bytes, err := os.ReadFile(s.filePath)
	if err != nil {
		// 文件不存在是正常情况（第一次运行），此时走默认数据分支。
		if errors.Is(err, os.ErrNotExist) {
			if defaultData != nil {
				// 把默认数据序列化成字节，再走后面的统一反序列化流程，
				// 这样“默认数据”和“真实文件”共用同一套解析路径，行为一致。
				bytes, err = json.Marshal(defaultData)
				if err != nil {
					return fmt.Errorf("序列化默认数据失败：%w", err)
				}
			} else {
				// 没有默认数据就直接返回，target 保持零值。
				return nil
			}
		} else {
			// 其他错误（权限、磁盘）都是真故障，必须往上抛。
			return fmt.Errorf("读取数据文件失败：%w", err)
		}
	}

	// 空文件同样视为“没有数据”，不当作解析错误。
	if len(bytes) == 0 {
		return nil
	}
	// 解析到调用方提供的目标结构。
	// 这里失败意味着文件损坏，必须报错——继续用零值会覆盖掉原有数据。
	if err := json.Unmarshal(bytes, target); err != nil {
		return fmt.Errorf("解析数据文件失败：%w", err)
	}
	return nil
}

// Write 把数据原子写入 JSON 文件。
//
// 原子性靠“先写临时文件、再 rename 替换”实现：
// rename 在同一文件系统内是原子操作，进程在写入中途崩掉也不会留下半个文件。
func (s *JSONStore) Write(data any) error {
	if s == nil {
		return ErrStoreNil
	}

	// 写操作需要独占，用写锁。
	s.mu.Lock()
	defer s.mu.Unlock()

	// 取出目录部分。只有当前目录（. 或空）时才跳过创建。
	dir := filepath.Dir(s.filePath)
	if dir != "." && dir != "" {
		// 目录已存在时 MkdirAll 直接返回 nil，所以不需要先判断。
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建数据目录失败：%w", err)
		}
	}

	// 序列化时带缩进，方便人工打开文件排查；程序读取不依赖格式。
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化数据失败：%w", err)
	}

	// 先写临时文件。临时文件和目标同目录，保证 rename 不跨文件系统。
	tempPath := s.filePath + ".tmp"
	if err := os.WriteFile(tempPath, bytes, 0o644); err != nil {
		return fmt.Errorf("写入临时数据文件失败：%w", err)
	}
	// 再原子替换。这一步成功才算真正落盘。
	if err := os.Rename(tempPath, s.filePath); err != nil {
		return fmt.Errorf("替换数据文件失败：%w", err)
	}
	return nil
}

// Mutate 在写锁内读取、修改并保存数据。
//
// 提供它是因为“读 → 改 → 写”如果分成三次调用，中间会插进别的请求，
// 造成丢失更新。整个流程在一把锁里完成才能保证一致性。
// mutate 收到的是文件中的原始数据，返回修改后的数据。
// 如果 mutate 返回错误，本次修改不会落盘。
func (s *JSONStore) Mutate(target any, mutate func(any) (any, error)) error {
	if s == nil {
		return ErrStoreNil
	}

	// 全程持有写锁，读和写都在锁内完成。
	s.mu.Lock()
	defer s.mu.Unlock()

	// 用内部的无锁版本读取，避免重复加锁造成死锁。
	if err := s.readLocked(target); err != nil {
		return err
	}

	// 交给调用方修改。它可以在这一步做业务校验并决定是否放弃。
	updated, err := mutate(target)
	if err != nil {
		// 修改被拒绝，文件保持原样。
		return err
	}
	// 写回。同样用无锁版本。
	return s.writeLocked(updated)
}

// readLocked 是 Read 的无锁版本，只供已经持锁的内部方法调用。
// 文件不存在或为空都视为“无数据”，返回 nil 让上层用零值继续。
func (s *JSONStore) readLocked(target any) error {
	bytes, err := os.ReadFile(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("读取数据文件失败：%w", err)
	}
	if len(bytes) == 0 {
		return nil
	}
	if err := json.Unmarshal(bytes, target); err != nil {
		return fmt.Errorf("解析数据文件失败：%w", err)
	}
	return nil
}

// writeLocked 是 Write 的无锁版本，供已经持锁的内部方法调用。
// 逻辑和 Write 完全一致，只是不再加锁，避免自己把自己锁死。
func (s *JSONStore) writeLocked(data any) error {
	dir := filepath.Dir(s.filePath)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建数据目录失败：%w", err)
		}
	}

	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化数据失败：%w", err)
	}

	tempPath := s.filePath + ".tmp"
	if err := os.WriteFile(tempPath, bytes, 0o644); err != nil {
		return fmt.Errorf("写入临时数据文件失败：%w", err)
	}
	if err := os.Rename(tempPath, s.filePath); err != nil {
		return fmt.Errorf("替换数据文件失败：%w", err)
	}
	return nil
}

// SortRefundApplications 按创建时间稳定排序退款申请。
//
// 用稳定排序保证创建时间相同时顺序不变，避免同一个查询结果两次返回顺序不同。
func SortRefundApplications(apps []RefundApplication) {
	sort.SliceStable(apps, func(i, j int) bool {
		return apps[i].CreatedAt.Before(apps[j].CreatedAt)
	})
}
