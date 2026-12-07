// session.go 控制台会话的内存存储。
//
// 只存 token 的 SHA-256 摘要，不存明文；Cookie 被 XSS 读到也只是一个随机串，
// 而日志/内存转储里不会出现可直接复用的 token。重启进程即全部失效——这是
// 刻意的取舍：少一份落盘凭据，少一个被窃取的面。
package panelauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"sync"
	"time"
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
	tokenHash [sha256.Size]byte
}

// SessionStore 并发安全的内存会话表。
type SessionStore struct {
	mu       sync.Mutex
	sessions map[[sha256.Size]byte]*sessionEntry
	max      int
}

// NewSessionStore 创建会话表；max<=0 时使用默认上限。
func NewSessionStore(max int) *SessionStore {
	if max <= 0 {
		max = defaultSessionBacklog
	}
	return &SessionStore{
		sessions: make(map[[sha256.Size]byte]*sessionEntry, max),
		max:      max,
	}
}

// Create 生成新 token（32 字节随机，base64url）并登记会话。
// 返回的 token 只用于写 Cookie；服务端只保留摘要。
func (s *SessionStore) Create(credentialID string, now time.Time, ttl time.Duration) (string, time.Time, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	hash := sha256.Sum256([]byte(token))
	expires := now.Add(ttl)

	s.mu.Lock()
	defer s.mu.Unlock()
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
		tokenHash: hash,
	}
	return token, expires, nil
}

// Get 校验 token 并刷新 LastSeen。
// 绝对过期或空闲超时都会删除会话并返回 false；idle<=0 时只检查绝对过期。
func (s *SessionStore) Get(token string, now time.Time, idle time.Duration) (Session, bool) {
	if token == "" {
		return Session{}, false
	}
	hash := sha256.Sum256([]byte(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	ent, ok := s.sessions[hash]
	if !ok {
		return Session{}, false
	}
	if !now.Before(ent.Expires) || (idle > 0 && now.Sub(ent.LastSeen) > idle) {
		delete(s.sessions, hash)
		return Session{}, false
	}
	ent.LastSeen = now
	return ent.Session, true
}

// Delete 删除指定 token；不存在时静默返回。
func (s *SessionStore) Delete(token string) {
	if token == "" {
		return
	}
	hash := sha256.Sum256([]byte(token))
	s.mu.Lock()
	delete(s.sessions, hash)
	s.mu.Unlock()
}

// DeleteAll 清空所有会话（改密码、切模式、凭据变化时使用）。
func (s *SessionStore) DeleteAll() {
	s.mu.Lock()
	s.sessions = make(map[[sha256.Size]byte]*sessionEntry, s.max)
	s.mu.Unlock()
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
	s.sweepLocked(now, idle)
	s.mu.Unlock()
}

func (s *SessionStore) sweepLocked(now time.Time, idle time.Duration) {
	for hash, ent := range s.sessions {
		if !now.Before(ent.Expires) || (idle > 0 && now.Sub(ent.LastSeen) > idle) {
			delete(s.sessions, hash)
		}
	}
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
	}
}
