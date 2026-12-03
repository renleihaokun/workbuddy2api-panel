package upstream

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestRouteFromQuota(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want RouteInfo
	}{
		{"model", map[string]any{"model": "deepseek-v4.1-flash-economy"}, RouteInfo{Model: "deepseek-v4.1-flash-economy"}},
		{"aliases", map[string]any{"upstream_model": "m1", "channel": "byteplus"}, RouteInfo{Model: "m1", Provider: "byteplus"}},
		{"provider alias", map[string]any{"model": "m", "provider_name": "volcengine"}, RouteInfo{Model: "m", Provider: "volcengine"}},
		{"nil", nil, RouteInfo{}},
		{"string", "economy", RouteInfo{}},
		{"array", []any{"m"}, RouteInfo{}},
		{"non-string model", map[string]any{"model": 123}, RouteInfo{}},
		{"trim and control", map[string]any{"model": "  deepseek-economy\n\t"}, RouteInfo{Model: "deepseek-economy"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := RouteFromQuota(c.v); got != c.want {
				t.Fatalf("got %+v want %+v", got, c.want)
			}
		})
	}
}

func TestRouteFromRouting(t *testing.T) {
	cases := []struct {
		name string
		v    any
		want RouteInfo
	}{
		{"model provider", map[string]any{"model": "deepseek-v4.1-flash", "provider": "volcengine"}, RouteInfo{Model: "deepseek-v4.1-flash", Provider: "volcengine"}},
		{"upstream alias", map[string]any{"upstream": "byteplus"}, RouteInfo{Provider: "byteplus"}},
		{"string", "volcengine", RouteInfo{}},
		{"nil", nil, RouteInfo{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := RouteFromRouting(c.v); got != c.want {
				t.Fatalf("got %+v want %+v", got, c.want)
			}
		})
	}
}

func TestRouteRawAndMerge(t *testing.T) {
	quotaRaw := json.RawMessage(`{"model":"deepseek-v4.1-flash-economy","channel":"byteplus"}`)
	if got := RouteFromQuotaRaw(quotaRaw); got.Model != "deepseek-v4.1-flash-economy" || got.Provider != "byteplus" {
		t.Fatalf("quota raw got %+v", got)
	}
	if got := RouteFromQuotaRaw(json.RawMessage(`"not-an-object"`)); got != (RouteInfo{}) {
		t.Fatalf("non-object raw got %+v", got)
	}
	routingRaw := json.RawMessage(`{"model":"deepseek-v4.1-flash","provider":"volcengine"}`)
	if got := RouteFromRoutingRaw(routingRaw); got.Model != "deepseek-v4.1-flash" || got.Provider != "volcengine" {
		t.Fatalf("routing raw got %+v", got)
	}

	base := RouteInfo{Model: "routing-model", Provider: "routing-provider"}
	got := base.Merge(RouteInfo{Model: "quota-model"})
	if got.Model != "quota-model" || got.Provider != "routing-provider" {
		t.Fatalf("merge got %+v", got)
	}
}

func TestRouteTruncatesLongValues(t *testing.T) {
	long := strings.Repeat("a", maxRouteFieldLen+20)
	got := RouteFromQuota(map[string]any{"model": long})
	if len(got.Model) != maxRouteFieldLen {
		t.Fatalf("len=%d want %d", len(got.Model), maxRouteFieldLen)
	}
}
