package session

import (
	"sync"

	"ai-agent/internal/db"
)

// DefaultStorePath 是会话历史的默认落盘位置，与退款数据同目录。
const DefaultStorePath = "data/sessions.json"

// fileData 是落盘文件的顶层结构。
//
// 外层包一层 map 而不是直接存数组，方便按用户名直接取，也方便以后加字段。
type fileData struct {
	Sessions map[string]*Session `json:"sessions"`
}

// Store 按用户名管理会话：内存索引 + 单一 JSON 文件落盘。
//
// 落盘复用 db.JSONStore：它已经实现“写临时文件再 rename”的原子替换，
// 中途崩掉不会留下半个文件。
type Store struct {
	mu       sync.RWMutex
	json     *db.JSONStore
	sessions map[string]*Session
}

// NewStore 加载已有历史。文件不存在时返回空集合，不报错。
func NewStore(path string) (*Store, error) {
	if path == "" {
		path = DefaultStorePath
	}

	store := &Store{
		json:     db.NewJSONStore(path),
		sessions: make(map[string]*Session),
	}

	var data fileData
	if err := store.json.Read(fileData{Sessions: map[string]*Session{}}, &data); err != nil {
		return nil, err
	}
	if data.Sessions != nil {
		store.sessions = data.Sessions
	}
	return store, nil
}

// Get 按用户名取会话；没有则新建一个空会话。
func (s *Store) Get(userID string) *Session {
	s.mu.Lock()
	defer s.mu.Unlock()

	if sess, ok := s.sessions[userID]; ok && sess != nil {
		return sess
	}

	sess := New(userID)
	s.sessions[userID] = sess
	return sess
}

// Save 把会话写回内存索引，并整体落盘。
//
// 每轮对话结束后调用一次。单用户场景下一次写入的数据量很小，
// 整体重写比增量维护简单得多，也不会出现文件与内存不一致的情况。
func (s *Store) Save(sess *Session) error {
	if sess == nil {
		return ErrSessionNil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	s.sessions[sess.UserID] = sess
	return s.json.Write(fileData{Sessions: s.sessions})
}

// Users 返回当前已有历史的用户名，用于启动时提示和排查。
func (s *Store) Users() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	users := make([]string, 0, len(s.sessions))
	for userID := range s.sessions {
		users = append(users, userID)
	}
	return users
}
