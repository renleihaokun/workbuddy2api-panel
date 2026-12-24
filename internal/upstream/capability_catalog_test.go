package upstream

import (
	"encoding/json"
	"testing"
)

func TestResolveCapabilitiesRemotePrecedence(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		mi       ModelInfo
		wantImg  bool
		wantTool bool
		wantReas bool
		wantOnly bool
		wantOff  bool
	}{
		{
			name: "远端明确 false 压过静态 true", model: "glm-5.3",
			mi:       ModelInfo{ID: "glm-5.3", CapabilityKnown: CapabilitySupportsImages, SupportsImages: false},
			wantTool: true, wantReas: true, wantOnly: true,
		},
		{
			name: "远端明确不支持推理时静态档位不冒出", model: "glm-5.3",
			mi:      ModelInfo{ID: "glm-5.3", CapabilityKnown: CapabilitySupportsReasoning | CapabilityEfforts, SupportsReasoning: false, Efforts: []string{"low"}},
			wantImg: true, wantTool: true,
		},
		{
			name: "远端明确空档位不回落静态", model: "glm-5.3",
			mi:      ModelInfo{ID: "glm-5.3", CapabilityKnown: CapabilitySupportsReasoning | CapabilityEfforts, SupportsReasoning: true, Efforts: []string{}},
			wantImg: true, wantTool: true, wantReas: true, wantOnly: true,
		},
		{
			name: "远端未给字段时落静态", model: "glm-5.3",
			mi:      ModelInfo{ID: "glm-5.3"},
			wantImg: true, wantTool: true, wantReas: true, wantOnly: true,
		},
		{
			name: "远端 only_reasoning=false 不被静态改回", model: "glm-5.3",
			mi:      ModelInfo{ID: "glm-5.3", CapabilityKnown: CapabilityOnlyReasoning, OnlyReasoning: false},
			wantImg: true, wantTool: true, wantReas: true, wantOnly: false,
		},
		{
			name: "远端 can_disable=false 不被静态改回", model: "glm-5.2",
			mi:      ModelInfo{ID: "glm-5.2", CapabilityKnown: CapabilityCanDisableThinking, CanDisableThinking: false},
			wantImg: true, wantTool: true, wantReas: true, wantOnly: true, wantOff: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ResolveModelCapabilities("cn", tc.mi, tc.mi.Efforts, tc.mi.DefaultEffort).Model
			if got.SupportsImages != tc.wantImg || got.SupportsToolCall != tc.wantTool ||
				got.SupportsReasoning != tc.wantReas || got.OnlyReasoning != tc.wantOnly ||
				got.CanDisableThinking != tc.wantOff {
				t.Fatalf("got image=%v tool=%v reasoning=%v only=%v disable=%v; want %v/%v/%v/%v/%v",
					got.SupportsImages, got.SupportsToolCall, got.SupportsReasoning, got.OnlyReasoning, got.CanDisableThinking,
					tc.wantImg, tc.wantTool, tc.wantReas, tc.wantOnly, tc.wantOff)
			}
		})
	}
}

func TestOptionalEffortsPresence(t *testing.T) {
	parse := func(raw string) ModelInfo {
		var e dynModelEntry
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return e.modelInfo()
	}

	missing := parse(`{"id":"glm-5.3","supportsReasoning":true}`)
	if missing.CapabilityKnown&CapabilityEfforts != 0 {
		t.Fatal("缺 supportedEfforts 却标记为远端已知")
	}
	if got := ResolveModelCapabilities("cn", missing, missing.Efforts, missing.DefaultEffort); !equalStrings(got.Efforts, []string{"low", "high", "max"}) {
		t.Fatalf("缺失时应落静态档位: %v", got.Efforts)
	}

	empty := parse(`{"id":"glm-5.3","supportsReasoning":true,"reasoning":{"supportedEfforts":[]}}`)
	if empty.CapabilityKnown&CapabilityEfforts == 0 {
		t.Fatal("明确空数组未标记为远端已知")
	}
	if got := ResolveModelCapabilities("cn", empty, empty.Efforts, empty.DefaultEffort); len(got.Efforts) != 0 {
		t.Fatalf("明确空数组不应回落静态: %v", got.Efforts)
	}

	nullValue := parse(`{"id":"glm-5.3","supportsReasoning":true,"reasoning":{"supportedEfforts":null}}`)
	if nullValue.CapabilityKnown&CapabilityEfforts != 0 {
		t.Fatal("null 应按未知处理")
	}
	if got := ResolveModelCapabilities("cn", nullValue, nullValue.Efforts, nullValue.DefaultEffort); len(got.Efforts) == 0 {
		t.Fatal("null 应允许静态兜底")
	}
}
