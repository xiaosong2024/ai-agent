package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
)

// JSONStore 是通用的本地 JSON 文件存储。
//
// 它只负责把任意可序列化数据读写到文件，并通过互斥锁保护并发访问。
// 具体数据如何校验、如何更新，由上层 Repository 决定。
type JSONStore struct {
	mu       sync.RWMutex
	filePath string
}

// NewJSONStore 创建一个 JSON 文件存储。
func NewJSONStore(filePath string) *JSONStore {
	if filePath == "" {
		filePath = DefaultRefundStorePath
	}
	return &JSONStore{filePath: filePath}
}

// Read 读取文件中的 JSON 数据。
// 文件不存在或内容为空时，调用方可以通过 defaultData 提供初始值。
func (s *JSONStore) Read(defaultData any, target any) error {
	if s == nil {
		return ErrStoreNil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	bytes, err := os.ReadFile(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if defaultData != nil {
				bytes, err = json.Marshal(defaultData)
				if err != nil {
					return fmt.Errorf("序列化默认数据失败：%w", err)
				}
			} else {
				return nil
			}
		} else {
			return fmt.Errorf("读取数据文件失败：%w", err)
		}
	}

	if len(bytes) == 0 {
		return nil
	}
	if err := json.Unmarshal(bytes, target); err != nil {
		return fmt.Errorf("解析数据文件失败：%w", err)
	}
	return nil
}

// Write 把数据原子写入 JSON 文件。
func (s *JSONStore) Write(data any) error {
	if s == nil {
		return ErrStoreNil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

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

// Mutate 在写锁内读取、修改并保存数据。
//
// mutate 收到的是文件中的原始数据，返回修改后的数据。
// 如果 mutate 返回错误，本次修改不会落盘。
func (s *JSONStore) Mutate(target any, mutate func(any) (any, error)) error {
	if s == nil {
		return ErrStoreNil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.readLocked(target); err != nil {
		return err
	}

	updated, err := mutate(target)
	if err != nil {
		return err
	}
	return s.writeLocked(updated)
}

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
func SortRefundApplications(apps []RefundApplication) {
	sort.SliceStable(apps, func(i, j int) bool {
		return apps[i].CreatedAt.Before(apps[j].CreatedAt)
	})
}
