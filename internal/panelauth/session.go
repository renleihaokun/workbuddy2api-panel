// session.go 控制台会话的并发安全存储，支持可选 SHA-256 摘要落盘持久化。
//
// 无论内存还是落盘文件（data/panel-sessions.json），都只存 token 的 SHA-256 摘要，
// 不存任何明文 token：日志、内存转储与备份文件均不会泄漏可直接复用的凭据；
// 重启/发版后已有未过期会话自动恢复，改密/改模式/手动退出仍即时作废。
package panelauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/atomicfile"
)

const (
	sessionFileVersion  = 1
	idlePersistInterval = 5 * time.Minute
)

// Session 一条已签发的控制台会话。
type Session struct {
	CredentialID string
	Created      time.Time
	LastSeen     time.Time
	Expires      time.Time
}

type sessionEntry struct {
	Session
	tokenHash     [sha256.Size]byte
	persistedSeen time.Time
}

type persistedSessionFile struct {
	Version  int                `json:"version"`
	SavedAt  time.Time          `json:"saved_at"`
	Sessions []persistedSession `json:"sessions"`
}

type persistedSession struct {
	TokenHash    string    `json:"token_hash"`
	CredentialID string    `json:"credential_id"`
	Created      time.Time `json:"created"`
	LastSeen     time.Time `json:"last_seen"`
	Expires      time.Time `json:"expires"`
}

// SessionStore 并发安全的控制台会话表。
// 当 persistPath 非空时，只将 token 摘要原子持久化到 0600 文件，重启不掉线。
type SessionStore struct {
	saveMu      sync.Mutex
	mu          sync.Mutex
	sessions    map[[sha256.Size]byte]*sessionEntry
	max         int
	persistPath string
	dirty       bool
	retryOnce   sync.Once
}

// NewSessionStore 创建纯内存会话表；max<=0 时使用默认上限。
func NewSessionStore(max int) *SessionStore {
	if max <= 0 {
		max = defaultSessionBacklog
	}
	return &SessionStore{
		sessions: make(map[[sha256.Size]byte]*sessionEntry, max),
		max:      max,
	}
}

// NewPersistentSessionStore 创建带磁盘持久化的会话表（path 为空时退回纯内存）。
// 仅持久化 token SHA-256 摘要，并在加载时剔除已绝对过期条目。
func NewPersistentSessionStore(path string, max int) *SessionStore {
	s := NewSessionStore(max)
	s.persistPath = path
	if path != "" {
		s.load(time.Now())
	}
	return s
}

// Persistent 报告是否启用了会话摘要持久化。
func (s *SessionStore) Persistent() bool {
	return s != nil && s.persistPath != ""
}

// Create 生成新 token（32 字节随机，base64url）并登记会话。
// 返回的 token 只用于写 Cookie；服务端与磁盘均只保留 SHA-256 摘要。
func (s *SessionStore) Create(credentialID string, now time.Time, ttl time.Duration) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	expires := now.Add(ttl)

	s.mu.Lock()
	s.sweepLocked(now, 0)
	if len(s.sessions) >= s.max {
		s.evictOldestLocked()
	}
	s.sessions[hash] = &sessionEntry{
		Session: Session{
			CredentialID: credentialID,
			Created:      now,
			LastSeen:     now,
			Expires:      expires,
		},
		tokenHash:     hash,
		persistedSeen: now,
	}
	s.dirty = true
	s.mu.Unlock()

	s.persist()
	return token, expires, nil
}

// Get 校验 token 并按需刷新 LastSeen。
// 绝对过期或空闲超时都会删除会话并返回 false；idle<=0 时只检查绝对过期。
func (s *SessionStore) Get(token string, now time.Time, idle time.Duration) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	hash := sha256.Sum256([]byte(token))

	var needPersist bool
	s.mu.Lock()
	ent, ok := s.sessions[hash]
	if !ok {
		s.mu.Unlock()
		return Session{}, false
	}
	if !now.Before(ent.Expires) || (idle > 0 && now.Sub(ent.LastSeen) > idle) {
		delete(s.sessions, hash)
		s.dirty = true
		s.mu.Unlock()
		s.persist()
		return Session{}, false
	}
	ent.LastSeen = now
	if idle > 0 {
		step := idle / 4
		if step < time.Second {
			step = time.Second
		}
		if step > idlePersistInterval {
			step = idlePersistInterval
		}
		if now.Sub(ent.persistedSeen) >= step {
			s.dirty = true
			needPersist = true
		}
	}
	sess := ent.Session
	s.mu.Unlock()

	if needPersist {
		s.persist()
	}
	return sess, true
}

// Delete 删除指定 token；不存在时静默返回。
func (s *SessionStore) Delete(token string) {
	if token == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	s.mu.Lock()
	if _, exists := s.sessions[hash]; exists {
		delete(s.sessions, hash)
		s.dirty = true
	}
	dirty := s.dirty
	s.mu.Unlock()

	if dirty {
		s.persist()
	}
}

// DeleteAll 清空所有会话（改密码、切模式、凭据变化时使用）。
func (s *SessionStore) DeleteAll() {
	s.mu.Lock()
	had := len(s.sessions) > 0
	s.sessions = make(map[[sha256.Size]byte]*sessionEntry, s.max)
	if had || s.persistPath != "" {
		s.dirty = true
	}
	s.mu.Unlock()

	s.persist()
}

// Len 返回当前会话数（测试/观测用）。
func (s *SessionStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// Sweep 清理已经过期/空闲超时的会话；可由登录路径或定时器调用。
func (s *SessionStore) Sweep(now time.Time, idle time.Duration) {
	s.mu.Lock()
	changed := s.sweepLocked(now, idle)
	s.mu.Unlock()
	if changed {
		s.persist()
	}
}

// Flush 在优雅停机前强制把未落盘的 LastSeen / 会话表写盘。
func (s *SessionStore) Flush() {
	if s == nil || s.persistPath == "" {
		return
	}
	s.mu.Lock()
	if len(s.sessions) > 0 {
		s.dirty = true
	}
	s.mu.Unlock()
	s.persist()
}

// StartRetry 在持久化失败后定期重试写盘；ctx 取消即停。正常的 Create/Get
// 请求仍会立即尝试写盘，这里只是为持续磁盘故障恢复后的 dirty 状态兜底。
func (s *SessionStore) StartRetry(ctx context.Context, interval time.Duration) {
	if s == nil || s.persistPath == "" || interval <= 0 {
		return
	}
	s.retryOnce.Do(func() {
		go func() {
			t := time.NewTicker(interval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					s.mu.Lock()
					dirty := s.dirty
					s.mu.Unlock()
					if dirty {
						s.persist()
					}
				}
			}
		}()
	})
}

func (s *SessionStore) sweepLocked(now time.Time, idle time.Duration) bool {
	changed := false
	for hash, ent := range s.sessions {
		if !now.Before(ent.Expires) || (idle > 0 && now.Sub(ent.LastSeen) > idle) {
			delete(s.sessions, hash)
			changed = true
		}
	}
	if changed {
		s.dirty = true
	}
	return changed
}

func (s *SessionStore) evictOldestLocked() {
	var oldestHash [sha256.Size]byte
	var oldest *sessionEntry
	for hash, ent := range s.sessions {
		if oldest == nil || ent.Created.Before(oldest.Created) {
			oldestHash, oldest = hash, ent
		}
	}
	if oldest != nil {
		delete(s.sessions, oldestHash)
		s.dirty = true
	}
}

func (s *SessionStore) load(now time.Time) {
	raw, err := os.ReadFile(s.persistPath)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("panelauth: 读取会话文件 %s 失败（按空会话表启动）: %v", s.persistPath, err)
		}
		return
	}
	var f persistedSessionFile
	if err := json.Unmarshal(raw, &f); err != nil {
		log.Printf("panelauth: 解析会话文件 %s 失败（按空会话表启动）: %v", s.persistPath, err)
		return
	}
	loaded := make([]*sessionEntry, 0, len(f.Sessions))
	for _, ps := range f.Sessions {
		if ps.TokenHash == "" || ps.CredentialID == "" || !now.Before(ps.Expires) {
			continue
		}
		dec, err := hex.DecodeString(ps.TokenHash)
		if err != nil || len(dec) != sha256.Size {
			continue
		}
		var hash [sha256.Size]byte
		copy(hash[:], dec)
		seen := ps.LastSeen
		if seen.IsZero() {
			seen = ps.Created
		}
		loaded = append(loaded, &sessionEntry{
			Session: Session{
				CredentialID: ps.CredentialID,
				Created:      ps.Created,
				LastSeen:     seen,
				Expires:      ps.Expires,
			},
			tokenHash:     hash,
			persistedSeen: seen,
		})
	}
	// 超出容量时保留最新创建的会话。
	if len(loaded) > s.max {
		sort.Slice(loaded, func(i, j int) bool {
			return loaded[i].Created.After(loaded[j].Created)
		})
		loaded = loaded[:s.max]
	}
	s.mu.Lock()
	for _, ent := range loaded {
		s.sessions[ent.tokenHash] = ent
	}
	s.mu.Unlock()
	if len(loaded) > 0 {
		log.Printf("panelauth: 已恢复 %d 条控制台会话摘要（%s）", len(loaded), s.persistPath)
	}
}

func (s *SessionStore) persist() {
	if s.persistPath == "" {
		return
	}
	// 严格维持 saveMu -> s.mu 加锁序：每次持 saveMu 后读取最新内存全貌，避免并发写乱序覆盖。
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.Lock()
	if !s.dirty {
		s.mu.Unlock()
		return
	}
	s.dirty = false
	rows := make([]persistedSession, 0, len(s.sessions))
	for _, ent := range s.sessions {
		ent.persistedSeen = ent.LastSeen
		rows = append(rows, persistedSession{
			TokenHash:    hex.EncodeToString(ent.tokenHash[:]),
			CredentialID: ent.CredentialID,
			Created:      ent.Created,
			LastSeen:     ent.LastSeen,
			Expires:      ent.Expires,
		})
	}
	s.mu.Unlock()

	sort.Slice(rows, func(i, j int) bool {
		if !rows[i].Created.Equal(rows[j].Created) {
			return rows[i].Created.Before(rows[j].Created)
		}
		return rows[i].TokenHash < rows[j].TokenHash
	})
	raw, err := json.MarshalIndent(persistedSessionFile{
		Version:  sessionFileVersion,
		SavedAt:  time.Now().UTC(),
		Sessions: rows,
	}, "", "  ")
	if err != nil {
		log.Printf("panelauth: 序列化会话文件失败: %v", err)
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return
	}
	if err := os.MkdirAll(filepath.Dir(s.persistPath), 0o755); err != nil {
		log.Printf("panelauth: 创建会话目录失败: %v", err)
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
		return
	}
	if err := atomicfile.Write(s.persistPath, raw, 0o600); err != nil {
		log.Printf("panelauth: 写入会话文件 %s 失败: %v", s.persistPath, err)
		s.mu.Lock()
		s.dirty = true
		s.mu.Unlock()
	}
}
