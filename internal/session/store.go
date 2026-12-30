package session

import (
	// sync 提供读写锁，保护内存里的会话索引。
	"sync"

	// db 提供通用的 JSON 文件读写能力，负责原子替换和初始文件创建。
	"ai-agent/internal/db"
)

// DefaultStorePath 是会话历史的默认落盘位置，与退款数据同目录。
// 单文件全量读写的方案只适合当前量级：会话一多就要拆成按会话分文件或换数据库。
const DefaultStorePath = "data/sessions.json"

// fileData 是落盘文件的顶层结构。
//
// 外层包一层 map 而不是直接存数组，方便按用户名直接取，也方便以后加字段。
type fileData struct {
	// Sessions 的键是用户名，值是该用户的整段对话历史。
	Sessions map[string]*Session `json:"sessions"`
}

// Store 按用户名管理会话：内存索引 + 单一 JSON 文件落盘。
//
// 落盘复用 db.JSONStore：它已经实现“写临时文件再 rename”的原子替换，
// 中途崩掉不会留下半个文件。
type Store struct {
	// mu 保护 sessions 这个 map。用读写锁是因为读远多于写：
	// 每轮只有最后落盘时写一次，中间要读很多次。
	mu sync.RWMutex
	// json 是底层文件读写器，路径在构造时就固定下来。
	json *db.JSONStore
	// sessions 是内存索引，进程启动时从文件加载，之后以内存为准。
	sessions map[string]*Session
}

// NewStore 加载已有历史。文件不存在时返回空集合，不报错。
//
// 文件不存在属于正常情况（第一次运行），不能当成失败；
// 但文件存在却解析失败要报错，因为那意味着数据损坏，继续跑会覆盖掉原有历史。
func NewStore(path string) (*Store, error) {
	// 路径为空时退回默认值，避免调用方漏传导致写到当前目录。
	if path == "" {
		path = DefaultStorePath
	}

	// 先把内存索引初始化成空 map，保证后续任何分支都不会拿到 nil map。
	store := &Store{
		json:     db.NewJSONStore(path),
		sessions: make(map[string]*Session),
	}

	// 声明目标结构，Read 会把文件内容解析到这里。
	var data fileData
	// 传入的默认值只在文件不存在时使用：它提供的是一个空集合，而不是报错。
	// 读失败直接返回错误，交给上层决定是否中止启动。
	if err := store.json.Read(fileData{Sessions: map[string]*Session{}}, &data); err != nil {
		return nil, err
	}
	// 文件存在但 sessions 字段为空时，保留构造时的空 map，避免把它替换成 nil。
	// 这一步很关键：nil map 在写入时会 panic。
	if data.Sessions != nil {
		store.sessions = data.Sessions
	}
	return store, nil
}

// Get 按用户名取会话；没有则新建一个空会话。
//
// 这里返回的是指针，调用方后续对会话的追加会直接反映到内存索引里，
// 不需要再手动放回去。
func (s *Store) Get(userID string) *Session {
	// 取会话可能顺带创建，所以用写锁而不是读锁。
	s.mu.Lock()
	defer s.mu.Unlock()

	// 已存在且非空就直接复用。判断 sess != nil 是为了兜住文件里存了 null 的异常数据。
	if sess, ok := s.sessions[userID]; ok && sess != nil {
		return sess
	}

	// 不存在时新建空会话并登记进索引，第一次对话就此开始。
	sess := New(userID)
	s.sessions[userID] = sess
	return sess
}

// Save 把会话写回内存索引，并整体落盘。
//
// 每轮对话结束后调用一次。单用户场景下一次写入的数据量很小，
// 整体重写比增量维护简单得多，也不会出现文件与内存不一致的情况。
func (s *Store) Save(sess *Session) error {
	// 空会话无法定位归属，属于调用方错误，直接拒绝。
	// 这样也能防止往文件里写一条 user_id 为空的垃圾记录。
	if sess == nil {
		return ErrSessionNil
	}

	// 加写锁：既要改内存索引，又要写文件，两步必须原子。
	s.mu.Lock()
	defer s.mu.Unlock()

	// 先更新内存索引。用会话自己的 UserID 当键，保证“谁的数据落在谁名下”，
	// 而不是盲目信任调用方传进来的键。
	s.sessions[sess.UserID] = sess
	// 再整体落盘。写入失败会把错误返回给上层，本轮对话按失败处理，
	// 因为内存和文件不一致时继续往下走会导致行为不可预期。
	return s.json.Write(fileData{Sessions: s.sessions})
}

// Users 返回当前已有历史的用户名，用于启动时提示和排查。
//
// 只读操作，用读锁即可，允许多个调用同时进行。
func (s *Store) Users() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()

	// 预分配容量，避免遍历过程中反复扩容。
	users := make([]string, 0, len(s.sessions))
	for userID := range s.sessions {
		users = append(users, userID)
	}
	return users
}
