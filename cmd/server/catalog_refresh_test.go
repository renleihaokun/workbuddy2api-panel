package main

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
	"github.com/linguo2625469/workbuddy2api-panel/internal/pool"
	"github.com/linguo2625469/workbuddy2api-panel/internal/upstream"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStartModelCatalogRefreshPeriodic(t *testing.T) {
	var cnCalls, glCalls atomic.Int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.Host {
			case "cn.example":
				if strings.HasSuffix(r.URL.Path, "/v3/config") {
					cnCalls.Add(1)
					return &http.Response{
						StatusCode: 200,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[
							{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","maxInputTokens":131072,"maxOutputTokens":8192}
						]}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{
						"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","credits":"x0.10"}],
						"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}]}}`)),
				}, nil
			case "global.example":
				if strings.HasSuffix(r.URL.Path, "/v3/config") {
					glCalls.Add(1)
					return &http.Response{
						StatusCode: 200,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[
							{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","maxInputTokens":131072,"maxOutputTokens":8192}
						]}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{
						"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash","credits":"x0.10"}],
						"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}]}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: 404,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		})},
		ChatBaseCN:     "https://cn.example",
		BillingBaseCN:  "https://cn.example",
		WebBaseCN:      "https://cn.example",
		ChatBaseGlobal: "https://global.example",
		GlobalEnabled:  true,
	}
	up.SetLegacyCatalogProbe(false)

	p := pool.New("")
	cnAcct := &auth.Auth{AccessToken: "at-cn", UID: "cn1", Domain: "www.workbuddy.cn"}
	_, _ = cnAcct.BackfillRealm()
	glAcct := &auth.Auth{AccessToken: "at-gl", UID: "gl1", Domain: "www.workbuddy.ai"}
	_, _ = glAcct.BackfillRealm()
	p.Add(cnAcct)
	p.Add(glAcct)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		startModelCatalogRefresh(ctx, up, p, 15*time.Millisecond, 0)
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cnCalls.Load() >= 2 && glCalls.Load() >= 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startModelCatalogRefresh did not stop after ctx cancel")
	}

	if cnCalls.Load() < 2 || glCalls.Load() < 2 {
		t.Fatalf("expected >=2 periodic refreshes for both realms, got cn=%d gl=%d", cnCalls.Load(), glCalls.Load())
	}
	if got := up.CatalogModelState("cn", "deepseek-v4.1-flash"); got != upstream.CatalogPresent {
		t.Errorf("cn catalog state = %v, want CatalogPresent", got)
	}
	if got := up.CatalogModelState("global", "deepseek-v4.1-flash"); got != upstream.CatalogPresent {
		t.Errorf("global catalog state = %v, want CatalogPresent", got)
	}
}

func TestStartModelCatalogRefreshFallsBackToSecondAccount(t *testing.T) {
	var okCN, okGL atomic.Int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			authz := r.Header.Get("Authorization")
			if authz == "Bearer bad-cn" || authz == "Bearer bad-gl" {
				return &http.Response{
					StatusCode: 500,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":500,"msg":"bad token"}`)),
				}, nil
			}
			switch r.URL.Host {
			case "cn.example":
				if strings.HasSuffix(r.URL.Path, "/v3/config") {
					okCN.Add(1)
					return &http.Response{
						StatusCode: 200,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"glm-5.3","name":"GLM-5.3"}]}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"glm-5.3","name":"GLM-5.3"}],"agents":[{"name":"cli","models":["glm-5.3"]}]}}`)),
				}, nil
			case "global.example":
				if strings.HasSuffix(r.URL.Path, "/v3/config") {
					okGL.Add(1)
					return &http.Response{
						StatusCode: 200,
						Header:     http.Header{"Content-Type": []string{"application/json"}},
						Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"glm-5.3","name":"GLM-5.3"}]}}`)),
					}, nil
				}
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"glm-5.3","name":"GLM-5.3"}],"agents":[{"name":"cli","models":["glm-5.3"]}]}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: 404,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{}`)),
			}, nil
		})},
		ChatBaseCN:     "https://cn.example",
		BillingBaseCN:  "https://cn.example",
		WebBaseCN:      "https://cn.example",
		ChatBaseGlobal: "https://global.example",
		GlobalEnabled:  true,
	}
	up.SetLegacyCatalogProbe(false)

	p := pool.New("")
	for _, a := range []*auth.Auth{
		{AccessToken: "bad-cn", UID: "cn1", Domain: "www.workbuddy.cn"},
		{AccessToken: "ok-cn", UID: "cn2", Domain: "www.workbuddy.cn"},
		{AccessToken: "bad-gl", UID: "gl1", Domain: "www.workbuddy.ai"},
		{AccessToken: "ok-gl", UID: "gl2", Domain: "www.workbuddy.ai"},
	} {
		_, _ = a.BackfillRealm()
		p.Add(a)
	}

	warmModelRatesWithCooldown(context.Background(), up, p, 0)
	if okCN.Load() != 1 || okGL.Load() != 1 {
		t.Fatalf("expected fallback to second account once per realm, got cn=%d gl=%d", okCN.Load(), okGL.Load())
	}
	if got := up.CatalogModelState("cn", "glm-5.3"); got != upstream.CatalogPresent {
		t.Errorf("cn catalog = %v, want CatalogPresent", got)
	}
	if got := up.CatalogModelState("global", "glm-5.3"); got != upstream.CatalogPresent {
		t.Errorf("global catalog = %v, want CatalogPresent", got)
	}
}

func TestStartModelCatalogRefreshSkipsWhenBatchGateTripped(t *testing.T) {
	var calls atomic.Int32
	up := &upstream.Client{
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls.Add(1)
			if strings.HasSuffix(r.URL.Path, "/v3/config") {
				return &http.Response{
					StatusCode: 200,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash"}]}}`)),
				}, nil
			}
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"code":0,"data":{"models":[{"id":"deepseek-v4.1-flash","name":"DeepSeek-V4.1-Flash"}],"agents":[{"name":"cli","models":["deepseek-v4.1-flash"]}]}}`)),
			}, nil
		})},
		ChatBaseCN:    "https://cn.example",
		BillingBaseCN: "https://cn.example",
		WebBaseCN:     "https://cn.example",
	}
	up.SetLegacyCatalogProbe(false)

	p := pool.New("")
	p.SetBatchDeadGate(2, 10*time.Minute)
	for _, uid := range []string{"cn1", "cn2", "cn3"} {
		a := &auth.Auth{AccessToken: "at", UID: uid, Domain: "www.workbuddy.cn"}
		_, _ = a.BackfillRealm()
		p.Add(a)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		startModelCatalogRefresh(ctx, up, p, 15*time.Millisecond, 0)
		close(done)
	}()

	// 等启动首次预热完成后触发批量闸门，验证后续周期不再继续打上游。
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	for _, uid := range []string{"cn1", "cn2"} {
		for i := 0; i < pool.SessionDeadThreshold(); i++ {
			p.NoteSessionDead(uid)
		}
	}
	if !p.BatchDeadGateStatus().Tripped {
		t.Fatal("expected batch_dead_gate to trip")
	}
	before := calls.Load()
	time.Sleep(70 * time.Millisecond)
	cancel()
	<-done
	after := calls.Load()
	if after > before+2 {
		t.Errorf("catalog refresh kept probing after batch gate tripped: before=%d after=%d", before, after)
	}
}
