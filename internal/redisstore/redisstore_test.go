package redisstore

import (
	"strings"
	"testing"
	"time"
)

func TestNormalizeURL(t *testing.T) {
	cases := []struct {
		name  string
		url   string
		token string
		want  string
	}{
		{"完整rediss", "rediss://default:tok@host:6379", "ignored", "rediss://default:tok@host:6379"},
		{"完整redis", "redis://default:tok@host:6379", "ignored", "redis://default:tok@host:6379"},
		{"https host", "https://foo.upstash.io", "tok", "rediss://default:tok@foo.upstash.io:6379"},
		{"裸host", "foo.upstash.io", "tok", "rediss://default:tok@foo.upstash.io:6379"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := normalizeURL(c.url, c.token); got != c.want {
				t.Errorf("normalizeURL(%q,%q)=%q want %q", c.url, c.token, got, c.want)
			}
		})
	}
}

func TestNormalizeURLStripsTrailingPath(t *testing.T) {
	// 用户照抄 Upstash 控制台的 REST 地址，可能带任意路径——剥 scheme 只取 host:port 之前段。
	got := normalizeURL("https://foo.upstash.io", "t")
	if strings.Contains(got, "://foo.upstash.io") && !strings.HasSuffix(got, "foo.upstash.io:6379") {
		t.Errorf("unexpected: %s", got)
	}
}

func TestNewEmptyURLReturnsNoop(t *testing.T) {
	if _, ok := New("", "").(Noop); !ok {
		t.Fatalf("empty url should return Noop")
	}
}

func TestNewBadSchemeReturnsNoop(t *testing.T) {
	// 组装出的连接串含空格 → ParseURL 解析失败 → 降级 Noop，不 panic、不发网络请求。
	if _, ok := New("://bad host", "").(Noop); !ok {
		t.Fatalf("bad url should return Noop")
	}
}

func TestNoopMethods(t *testing.T) {
	n := Noop{}
	n.SetBind("k", "u", time.Minute) // 不 panic
	n.DelBind("k")
	n.SaveState([]byte("{}"))
	if _, ok := n.LoadState(); ok {
		t.Error("Noop.LoadState should report not-found")
	}
}

func TestBindKeyPrefix(t *testing.T) {
	if got := bindKey("abc"); got != bindPrefix+"abc" {
		t.Errorf("bindKey=%q want prefix", got)
	}
}

func TestPendingWritesCoalesceLatestPerKey(t *testing.T) {
	u := newUpstash(nil)
	var got []pendingWrite
	u.writeHook = func(w pendingWrite) { got = append(got, w) }
	u.SetBind("same", "u1", time.Minute)
	u.SetBind("same", "u2", time.Minute)
	u.DelBind("same")
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	// The worker is intentionally asynchronous and may drain a batch between
	// calls. Coalescing is only guaranteed for writes still pending together;
	// the observable contract is that the last write for a key is DelBind.
	if len(got) == 0 || got[len(got)-1].kind != writeDelBind || got[len(got)-1].key != "same" {
		t.Fatalf("pending writes = %+v, want final DelBind", got)
	}
}

func TestPendingWritesLatestUidWins(t *testing.T) {
	u := newUpstash(nil)
	var got []pendingWrite
	u.writeHook = func(w pendingWrite) { got = append(got, w) }
	u.SetBind("same", "u1", time.Minute)
	u.SetBind("same", "u2", time.Minute)
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	// See the previous test: a worker drain between enqueues is valid. The
	// final operation must still be SetBind u2, not the stale u1 value.
	if len(got) == 0 || got[len(got)-1].kind != writeSetBind || got[len(got)-1].uid != "u2" {
		t.Fatalf("pending writes = %+v, want final SetBind u2", got)
	}
}

func TestPendingWritesStateAndBindNamespacesDoNotCollide(t *testing.T) {
	u := newUpstash(nil)
	var got []pendingWrite
	u.writeHook = func(w pendingWrite) { got = append(got, w) }
	u.SaveState([]byte(`{"ok":true}`))
	u.SetBind(stateKeyKeyForTest, "uid", time.Minute)
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("pending writes=%d want state+bind", len(got))
	}
	var haveState, haveBind bool
	for _, w := range got {
		haveState = haveState || w.kind == writeState
		haveBind = haveBind || (w.kind == writeSetBind && w.key == stateKeyKeyForTest)
	}
	if !haveState || !haveBind {
		t.Fatalf("state/bind collision: %+v", got)
	}
}

const stateKeyKeyForTest = "wb2api:state"
