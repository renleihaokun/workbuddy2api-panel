package panel

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

const (
	maxCockpitUploadBytes = 32 << 20
	maxCockpitAccounts    = 5000
)

// cockpitAccount 映射 cockpit tools 导出格式的单个账号。
type cockpitAccount struct {
	ID             string `json:"id"`
	Email          string `json:"email"`
	UID            string `json:"uid"`
	Nickname       string `json:"nickname"`
	AccessToken    string `json:"access_token"`
	RefreshToken   string `json:"refresh_token"`
	TokenType      string `json:"token_type"`
	ExpiresAt      int64  `json:"expires_at"`
	Domain         string `json:"domain"`
	DosageNotify   string `json:"dosage_notify_code"`
	PaymentType    string `json:"payment_type"`
	Status         string `json:"status"`
	UsageUpdatedAt int64  `json:"usage_updated_at"`
	LastCheckin    int64  `json:"last_checkin_time"`
	CheckinStreak  int    `json:"checkin_streak"`
	CreatedAt      int64  `json:"created_at"`
	LastUsed       int64  `json:"last_used"`
}

// importCockpit 接收 cockpit tools 导出的 JSON 文件，批量导入账号到池中。
//
//	POST /panel/api/import/cockpit
//	Content-Type: multipart/form-data
//	Body: file=<json>
//
// 返回 {ok, total, imported, skipped, errors}。
func (p *Panel) importCockpit(w http.ResponseWriter, r *http.Request) {
	// 从上传开始计时：慢速上传期间若账号被删除，本轮导入不得把它写回来。
	importStarted := time.Now()
	expectedByUID := map[string]string{}
	if p.cfg.AuthDir != "" {
		p.accountMu.Lock()
		snapshot, snapErr := auth.SnapshotRefreshTokens(p.cfg.AuthDir)
		p.accountMu.Unlock()
		if snapErr != nil {
			writeErr(w, http.StatusInternalServerError, "snapshot auth tokens: "+snapErr.Error())
			return
		}
		expectedByUID = snapshot
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCockpitUploadBytes)
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "upload exceeds 32 MiB")
			return
		}
		writeErr(w, http.StatusBadRequest, "parse form: "+err.Error())
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeErr(w, http.StatusBadRequest, "missing file field: "+err.Error())
		return
	}
	defer file.Close()

	raw, err := io.ReadAll(io.LimitReader(file, maxCockpitUploadBytes+1))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "read file: "+err.Error())
		return
	}
	if len(raw) > maxCockpitUploadBytes {
		writeErr(w, http.StatusRequestEntityTooLarge, "upload exceeds 32 MiB")
		return
	}

	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('[') {
		writeErr(w, http.StatusBadRequest, "invalid json: expected accounts array")
		return
	}
	accounts := make([]cockpitAccount, 0, maxCockpitAccounts)
	for dec.More() {
		if len(accounts) >= maxCockpitAccounts {
			writeErr(w, http.StatusBadRequest, fmt.Sprintf("too many accounts (max %d)", maxCockpitAccounts))
			return
		}
		var acc cockpitAccount
		if err := dec.Decode(&acc); err != nil {
			writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
			return
		}
		accounts = append(accounts, acc)
	}
	if _, err := dec.Token(); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json: "+err.Error())
		return
	}
	if len(accounts) == 0 {
		writeErr(w, http.StatusBadRequest, "empty accounts array")
		return
	}

	var total, imported, overwritten, skipped int
	var errs []string
	type warmJob struct {
		a     *auth.Auth
		realm string
	}
	var warmJobs []warmJob
	// overwrite=1 才允许覆盖已存在的账号。默认跳过（覆盖会把好号写成死号：
	// 导出文件里的 RT 往往早已被轮换，直接盖上去 = 本来能用的号变成要重登）。
	overwrite := r.FormValue("overwrite") == "1"
	for _, acc := range accounts {
		// 与删号共用 accountMu：删除发生在本轮导入开始之后时，旧导入不得把
		// 已删账号重新写回。若导入先拿到锁，随后删号会把它再删掉。
		p.accountMu.Lock()
		uid := strings.TrimSpace(acc.UID)
		at := strings.TrimSpace(acc.AccessToken)
		rt := strings.TrimSpace(acc.RefreshToken)
		if uid == "" || at == "" || rt == "" {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("missing required fields (id=%s)", acc.ID))
			continue
		}
		if !validImportUID(uid) {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("invalid uid (id=%s)", acc.ID))
			continue
		}
		if p.accountDeletedAfterLocked(uid, importStarted) {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("uid=%s was removed during import; skipped", uid))
			continue
		}
		if files, findErr := auth.FindFilesByUID(p.cfg.AuthDir, uid); findErr != nil {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("uid=%s: scan auth files failed: %v", uid, findErr))
			continue
		} else if len(files) > 1 {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("uid=%s: multiple auth files exist; clean up duplicates before import", uid))
			continue
		}
		// 已存在（池里或 auths 目录里有同名文件）且未显式 overwrite → 跳过。
		existingFile := p.authFileForUID(uid)
		_, inPool := p.cfg.Pool.Status(uid)
		fileExists := false
		expectedDiskRT := expectedByUID[uid]
		if _, err := os.Stat(existingFile); err == nil {
			fileExists = true
		}
		if fileExists && expectedDiskRT == "" {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("uid=%s: auth file appeared after import start; retry import", uid))
			continue
		}
		replacing := inPool || fileExists
		if replacing && !overwrite {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("uid=%s 已存在，已跳过（覆盖会替换现有凭证；确需覆盖请加 overwrite=1）", uid))
			continue
		}

		// 按 domain 推断 realm：workbuddy.ai 家族 → global，否则 cn。
		realm := auth.ResolveRealm("", acc.Domain)

		// cockpit tools 的 expires_at 为毫秒时间戳，转为秒。
		expiresAt := acc.ExpiresAt / 1000
		if expiresAt <= 0 {
			expiresAt = time.Now().Add(365 * 24 * time.Hour).Unix()
		}

		nickname := acc.Nickname
		if strings.TrimSpace(nickname) == "" {
			nickname = acc.Email
		}

		a := &auth.Auth{
			AccessToken:  at,
			RefreshToken: rt,
			ExpiresAt:    expiresAt,
			Domain:       acc.Domain,
			UID:          uid,
			Nickname:     nickname,
			// 就地写已存在的那份（同 authFileForUID 口径），不在旁边新建同 uid 第二份。
			FilePath: existingFile,
		}
		a.SetExpectedDiskRefreshToken(expectedDiskRT)
		a.SetRequireExistingFile(fileExists || inPool || expectedDiskRT != "")

		if realm == "global" {
			if _, err := auth.BackfillRealmFor(a, "global"); err != nil {
				p.accountMu.Unlock()
				skipped++
				errs = append(errs, fmt.Sprintf("uid=%s: set realm failed: %v", uid, err))
				continue
			}
		} else {
			_, _ = a.BackfillRealm()
		}

		// 合并写：覆盖导入时保留 device_token / proxy / weight 等手写键
		//（同类项目 issue #210/#187 就是「刷新/导入把 proxy 冲掉了」）。
		if err := a.SaveAtomicMerged(); err != nil {
			p.accountMu.Unlock()
			skipped++
			errs = append(errs, fmt.Sprintf("uid=%s: save auth failed: %v", uid, err))
			continue
		}

		p.cfg.Pool.Add(a)
		// 新凭证 = RT 已换：旧的「RT 判死」标记不再成立（是否真活由后续请求说话）。
		p.cfg.Pool.ClearRefreshTokenDead(uid)
		if replacing {
			// 覆盖导入**不自动解禁**：导入的凭证可能本身就是死的，解禁只会把死号
			// 放回选号池反复被选中。解禁交给运维（面板 revive）或后续成功请求。
			overwritten++
		} else {
			p.cfg.Pool.Revive(uid)
			imported++
		}
		p.accountMu.Unlock()
		warmJobs = append(warmJobs, warmJob{a: a, realm: realm})
	}

	runWarmOne := func(w warmJob) {
		// 顺带签到/激活（幂等；失败仅记日志，不阻断导入），单号步间留微短间隔。
		if w.realm == "global" {
			if activated, err := p.cfg.Upstream.GlobalCompleteRegistration(w.a); err != nil {
				log.Printf("panel: import global 注册激活 uid=%s: %v", w.a.UID, err)
			} else if activated {
				log.Printf("panel: import global 注册激活 uid=%s 完成", w.a.UID)
			}
			if gap := p.batchSubDelay(); gap > 0 {
				time.Sleep(gap)
			}
			if claimed, err := p.cfg.Upstream.ClaimTrial(w.a); err != nil {
				log.Printf("panel: import global trial uid=%s: %v", w.a.UID, err)
			} else if claimed {
				log.Printf("panel: import global trial uid=%s 已领", w.a.UID)
			}
		} else {
			if err := p.cfg.Upstream.DailyCheckin(w.a); err != nil {
				log.Printf("panel: import checkin uid=%s: %v", w.a.UID, err)
			}
		}
		if gap := p.batchSubDelay(); gap > 0 {
			time.Sleep(gap)
		}
		if rm, tt, err := p.cfg.Upstream.UserResource(w.a); err == nil {
			p.cfg.Pool.ReenableIfCredits(w.a.UID, rm, tt)
		}
	}
	// 单号导入保持同步预热（确保 UI/基线测试立刻见效）；多号批量 JSON 导入改为走池闸门
	// 异步串行随机停顿预热，避免一次性导入几十个号时同秒爆发上百上游请求。
	if len(warmJobs) == 1 {
		runWarmOne(warmJobs[0])
	} else if len(warmJobs) > 1 {
		jobs := warmJobs
		go p.cfg.Pool.BatchForEach(len(jobs), func(i int) {
			runWarmOne(jobs[i])
		})
	}

	total = len(accounts)
	log.Printf("panel: cockpit import finished total=%d imported=%d overwritten=%d skipped=%d",
		total, imported, overwritten, skipped)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"total":       total,
		"imported":    imported,
		"overwritten": overwritten,
		"skipped":     skipped,
		"errors":      errs,
	})
}

// validImportUID 校验导入 uid 是否可用于拼文件名（同 login.go validUID 口径）。
func validImportUID(uid string) bool {
	if uid == "" || len(uid) > 64 {
		return false
	}
	for _, c := range uid {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}
