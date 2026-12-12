// Package apikeys 管理网关多 API Key（/v1/* 与 /status），与控制台认证完全解耦。
//
// 安全原则：
//   - 磁盘（data/api-keys.json，0600 原子写入）仅存 SHA-256 摘要与掩码预览前缀，绝不存明文；
//   - 创建时一次性返回完整明文密钥，之后不可找回，防止配置/备份泄漏整批凭证；
//   - 常量时间比较 SHA-256 摘要；一旦存在任一托管 Key（即使全被停用），网关仍保持 fail-closed。
package apikeys

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/linguo2625469/workbuddy2api-panel/internal/atomicfile"
)

const (
	fileVersion         = 1
	generatedBytes      = 32
	tokenPrefix         = "wb-"
	minCustomSecretLen  = 16
	maxCustomSecretLen  = 256
	maxNameRunes        = 64
	maxNoteRunes        = 200
	usageFlushInterval  = 10 * time.Second
	hashPrefix          = "sha256:"
	LegacyConfigKeyID   = "_config"
	LegacyConfigKeyName = "配置文件兼容密钥"
	EnvKeyID            = "_env"
	EnvKeyName          = "环境变量密钥"
)

var (
	ErrNotFound        = errors.New("api key not found")
	ErrDuplicateSecret = errors.New("api key secret already exists")
	ErrInvalidInput    = errors.New("invalid api key input")
	ErrPersistBlocked  = errors.New("api keys file was corrupted on startup; persistence blocked to avoid data loss")
)

// Record 一条托管网关密钥的落盘结构（无明文）。
type Record struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Note         string    `json:"note,omitempty"`
	Prefix       string    `json:"prefix"`
	Hash         string    `json:"hash"` // "sha256:<64hex>"
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	LastUsedAt   time.Time `json:"last_used_at,omitempty"`
	RequestCount int64     `json:"request_count,omitempty"`
}

// View 对外（面板/统计）返回的脱敏视图（不含 Hash）。
type View struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Note         string    `json:"note,omitempty"`
	Prefix       string    `json:"prefix"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	LastUsedAt   time.Time `json:"last_used_at,omitempty"`
	RequestCount int64     `json:"request_count,omitempty"`
}

// VerifiedKey 一次网关鉴权通过后的密钥身份，供请求日志与用量统计归因。
type VerifiedKey struct {
	ID     string
	Name   string
	Source string // "managed" | "config" | "env"
}

// UpdatePatch 修改密钥元数据/启停状态（nil 字段表示保持不变）。
type UpdatePatch struct {
	Name    *string
	Note    *string
	Enabled *bool
}

type keyEntry struct {
	rec    Record
	digest [sha256.Size]byte
}

type fileSchema struct {
	Version int      `json:"version"`
	SavedAt string   `json:"saved_at"`
	Keys    []Record `json:"keys"`
}

// Store 并发安全的多 API Key 仓库。
type Store struct {
	opMu           sync.Mutex // 串行化 修改内存→写盘→失败回滚 的事务
	saveMu         sync.Mutex
	mu             sync.Mutex
	path           string
	entries        []*keyEntry
	dirtyUsage     bool
	persistBlocked bool

	stopOnce sync.Once
	stop     chan struct{}
	done     chan struct{}
}

// NewStore 构建 Store 并从 path（可为空，测试用）加载已有密钥。
func NewStore(path string) *Store {
	s := &Store{
		path: path,
		stop: make(chan struct{}),
		done: make(chan struct{}),
	}
	if path != "" {
		s.load()
	}
	return s
}

// Start 启动后台定时刷新，把命中计数与最近使用时间定期写盘。
func (s *Store) Start() {
	if s == nil {
		return
	}
	go func() {
		defer close(s.done)
		t := time.NewTicker(usageFlushInterval)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				_ = s.Flush()
				return
			case <-t.C:
				_ = s.flushUsageIfDirty()
			}
		}
	}()
}

// Stop 停止后台刷盘并做最后一次落盘。
func (s *Store) Stop() {
	if s == nil {
		return
	}
	s.stopOnce.Do(func() { close(s.stop) })
	<-s.done
}

// Flush 强制将内存状态同步到磁盘。
func (s *Store) Flush() error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	if s.persistBlocked {
		s.mu.Unlock()
		return ErrPersistBlocked
	}
	hasUsage := s.dirtyUsage
	s.mu.Unlock()
	if !hasUsage {
		return nil
	}
	return s.persist(true)
}

func (s *Store) flushUsageIfDirty() error {
	s.mu.Lock()
	dirty := s.dirtyUsage && !s.persistBlocked
	s.mu.Unlock()
	if !dirty {
		return nil
	}
	return s.persist(true)
}

// Create 新增一把 API Key；customSecret 留空时随机生成，非空时校验并入库。
// 成功时唯一一次返回完整 plainSecret，随后服务端不再保存明文。
func (s *Store) Create(name, note, customSecret string, now time.Time) (View, string, error) {
	name = strings.TrimSpace(name)
	note = strings.TrimSpace(note)
	if name == "" || utf8.RuneCountInString(name) > maxNameRunes {
		return View{}, "", fmt.Errorf("%w: name must be 1-%d chars", ErrInvalidInput, maxNameRunes)
	}
	if utf8.RuneCountInString(note) > maxNoteRunes {
		return View{}, "", fmt.Errorf("%w: note must be <= %d chars", ErrInvalidInput, maxNoteRunes)
	}

	plain := strings.TrimSpace(customSecret)
	if plain == "" {
		raw := make([]byte, generatedBytes)
		if _, err := rand.Read(raw); err != nil {
			return View{}, "", fmt.Errorf("generate secret: %w", err)
		}
		plain = tokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	} else {
		if plain != customSecret || strings.IndexFunc(plain, unicode.IsSpace) >= 0 {
			return View{}, "", fmt.Errorf("%w: secret must not contain whitespace", ErrInvalidInput)
		}
		if len(plain) < minCustomSecretLen || len(plain) > maxCustomSecretLen {
			return View{}, "", fmt.Errorf("%w: secret length must be %d-%d bytes", ErrInvalidInput, minCustomSecretLen, maxCustomSecretLen)
		}
	}

	id, err := newKeyID()
	if err != nil {
		return View{}, "", err
	}
	digest := sha256.Sum256([]byte(plain))
	rec := Record{
		ID:        id,
		Name:      name,
		Note:      note,
		Prefix:    maskSecret(plain),
		Hash:      hashPrefix + hex.EncodeToString(digest[:]),
		Enabled:   true,
		CreatedAt: now.UTC(),
	}

	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	if s.persistBlocked {
		s.mu.Unlock()
		return View{}, "", ErrPersistBlocked
	}
	for _, ent := range s.entries {
		if subtle.ConstantTimeCompare(ent.digest[:], digest[:]) == 1 {
			s.mu.Unlock()
			return View{}, "", ErrDuplicateSecret
		}
	}
	s.entries = append(s.entries, &keyEntry{rec: rec, digest: digest})
	s.dirtyUsage = false
	s.mu.Unlock()

	if err := s.persist(false); err != nil {
		// 回滚刚追加的记录，避免内存与盘不一致。
		s.mu.Lock()
		for i := len(s.entries) - 1; i >= 0; i-- {
			if s.entries[i].rec.ID == id {
				s.entries = append(s.entries[:i], s.entries[i+1:]...)
				break
			}
		}
		s.mu.Unlock()
		return View{}, "", err
	}
	return viewFrom(rec), plain, nil
}

// VerifySecret 常量时间校验裸 secret；命中且处于启用状态才返回 VerifiedKey。
func (s *Store) VerifySecret(secret string, now time.Time) (VerifiedKey, bool) {
	if s == nil || secret == "" {
		return VerifiedKey{}, false
	}
	sum := sha256.Sum256([]byte(secret))
	s.mu.Lock()
	defer s.mu.Unlock()

	var matched *keyEntry
	for _, ent := range s.entries {
		if subtle.ConstantTimeCompare(ent.digest[:], sum[:]) == 1 {
			matched = ent
		}
	}
	if matched == nil || !matched.rec.Enabled {
		return VerifiedKey{}, false
	}
	matched.rec.LastUsedAt = now.UTC()
	matched.rec.RequestCount++
	s.dirtyUsage = true
	return VerifiedKey{
		ID:     matched.rec.ID,
		Name:   matched.rec.Name,
		Source: "managed",
	}, true
}

// Update 修改密钥的名称、备注或启停状态，并同步原子写盘。
func (s *Store) Update(id string, patch UpdatePatch) (View, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	if s.persistBlocked {
		s.mu.Unlock()
		return View{}, ErrPersistBlocked
	}
	var target *keyEntry
	for _, ent := range s.entries {
		if ent.rec.ID == id {
			target = ent
			break
		}
	}
	if target == nil {
		s.mu.Unlock()
		return View{}, ErrNotFound
	}
	prev := target.rec
	next := prev
	if patch.Name != nil {
		n := strings.TrimSpace(*patch.Name)
		if n == "" || utf8.RuneCountInString(n) > maxNameRunes {
			s.mu.Unlock()
			return View{}, fmt.Errorf("%w: name must be 1-%d chars", ErrInvalidInput, maxNameRunes)
		}
		next.Name = n
	}
	if patch.Note != nil {
		nt := strings.TrimSpace(*patch.Note)
		if utf8.RuneCountInString(nt) > maxNoteRunes {
			s.mu.Unlock()
			return View{}, fmt.Errorf("%w: note must be <= %d chars", ErrInvalidInput, maxNoteRunes)
		}
		next.Note = nt
	}
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	target.rec = next
	s.dirtyUsage = false
	s.mu.Unlock()

	if err := s.persist(false); err != nil {
		s.mu.Lock()
		target.rec = prev
		s.mu.Unlock()
		return View{}, err
	}
	return viewFrom(next), nil
}

// Delete 永久删除一把托管密钥并同步原子写盘。
func (s *Store) Delete(id string) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	s.mu.Lock()
	if s.persistBlocked {
		s.mu.Unlock()
		return ErrPersistBlocked
	}
	idx := -1
	for i, ent := range s.entries {
		if ent.rec.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return ErrNotFound
	}
	removed := s.entries[idx]
	s.entries = append(s.entries[:idx], s.entries[idx+1:]...)
	s.dirtyUsage = false
	s.mu.Unlock()

	if err := s.persist(false); err != nil {
		s.mu.Lock()
		// 恢复原位置。
		tail := append([]*keyEntry{removed}, s.entries[idx:]...)
		s.entries = append(s.entries[:idx], tail...)
		s.mu.Unlock()
		return err
	}
	return nil
}

// List 返回所有托管密钥的脱敏视图（按创建时间从旧到新）。
func (s *Store) List() []View {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]View, 0, len(s.entries))
	for _, ent := range s.entries {
		out = append(out, viewFrom(ent.rec))
	}
	return out
}

// NameByID 解析 key_id 的可读名与当前是否在册；覆盖托管 Key 与兼容虚拟 ID。
func (s *Store) NameByID(id string) (string, bool) {
	switch id {
	case "":
		return "", false
	case LegacyConfigKeyID:
		return LegacyConfigKeyName, true
	case EnvKeyID:
		return EnvKeyName, true
	}
	if s == nil {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ent := range s.entries {
		if ent.rec.ID == id {
			return ent.rec.Name, true
		}
	}
	return "", false
}

// Counts 返回 (总密钥数, 当前启用数)。
func (s *Store) Counts() (total, enabled int) {
	if s == nil {
		return 0, 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ent := range s.entries {
		total++
		if ent.rec.Enabled {
			enabled++
		}
	}
	return total, enabled
}

// HasAny 只要存在至少 1 条托管 Key（哪怕全部已禁用）或密钥文件读取/解析受损时
// 即返回 true，用于网关 fail-closed：避免受损或全禁用时意外回落无鉴权开放模式。
func (s *Store) HasAny() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistBlocked || len(s.entries) > 0
}

// PersistBlocked 报告启动加载密钥文件时是否因读取/解析失败进入只读保护与 fail-closed 状态。
func (s *Store) PersistBlocked() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistBlocked
}

func (s *Store) load() {
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return
		}
		s.persistBlocked = true
		log.Printf("ERROR: [apikeys] 读取 %s 失败（%v），已禁止写入以防覆盖原文件", s.path, err)
		return
	}
	var f fileSchema
	if err := json.Unmarshal(raw, &f); err != nil {
		s.persistBlocked = true
		log.Printf("ERROR: [apikeys] 解析 %s 失败（%v），已禁止写入以防覆盖原文件", s.path, err)
		return
	}
	entries := make([]*keyEntry, 0, len(f.Keys))
	for _, rec := range f.Keys {
		dig, ok := parseHash(rec.Hash)
		if !ok || rec.ID == "" {
			continue
		}
		entries = append(entries, &keyEntry{rec: rec, digest: dig})
	}
	if len(f.Keys) > 0 && len(entries) == 0 {
		s.persistBlocked = true
		log.Printf("ERROR: [apikeys] %s 含 %d 条记录但无一有效，已禁止写入并保持网关 fail-closed", s.path, len(f.Keys))
		return
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return entries[i].rec.CreatedAt.Before(entries[j].rec.CreatedAt)
	})
	s.entries = entries
	if len(entries) > 0 {
		log.Printf("[apikeys] 已加载 %d 把托管 API Key（%s）", len(entries), s.path)
	}
}

func (s *Store) persist(onlyIfUsageDirty bool) error {
	if s.path == "" {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()

	s.mu.Lock()
	if s.persistBlocked {
		s.mu.Unlock()
		return ErrPersistBlocked
	}
	if onlyIfUsageDirty && !s.dirtyUsage {
		s.mu.Unlock()
		return nil
	}
	retryUsageDirty := s.dirtyUsage
	s.dirtyUsage = false
	rows := make([]Record, 0, len(s.entries))
	for _, ent := range s.entries {
		rows = append(rows, ent.rec)
	}
	s.mu.Unlock()

	raw, err := json.MarshalIndent(fileSchema{
		Version: fileVersion,
		SavedAt: time.Now().UTC().Format(time.RFC3339),
		Keys:    rows,
	}, "", "  ")
	if err != nil {
		s.restoreUsageDirty(onlyIfUsageDirty, retryUsageDirty)
		return fmt.Errorf("marshal api keys: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		s.restoreUsageDirty(onlyIfUsageDirty, retryUsageDirty)
		return fmt.Errorf("mkdir api keys dir: %w", err)
	}
	if err := atomicfile.Write(s.path, raw, 0o600); err != nil {
		s.restoreUsageDirty(onlyIfUsageDirty, retryUsageDirty)
		return fmt.Errorf("write api keys: %w", err)
	}
	return nil
}

func (s *Store) restoreUsageDirty(onlyIfUsageDirty, wasDirty bool) {
	if !wasDirty {
		return
	}
	s.mu.Lock()
	s.dirtyUsage = true
	s.mu.Unlock()
}

func viewFrom(r Record) View {
	return View{
		ID:           r.ID,
		Name:         r.Name,
		Note:         r.Note,
		Prefix:       r.Prefix,
		Enabled:      r.Enabled,
		CreatedAt:    r.CreatedAt,
		LastUsedAt:   r.LastUsedAt,
		RequestCount: r.RequestCount,
	}
}

func parseHash(h string) ([sha256.Size]byte, bool) {
	var out [sha256.Size]byte
	if !strings.HasPrefix(h, hashPrefix) {
		return out, false
	}
	b, err := hex.DecodeString(strings.TrimPrefix(h, hashPrefix))
	if err != nil || len(b) != sha256.Size {
		return out, false
	}
	copy(out[:], b)
	return out, true
}

func newKeyID() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return "k_" + hex.EncodeToString(b[:]), nil
}

func maskSecret(s string) string {
	n := len(s)
	if n >= 14 {
		return s[:7] + "..." + s[n-4:]
	}
	if n >= 8 {
		return s[:3] + "..." + s[n-2:]
	}
	return "***"
}
