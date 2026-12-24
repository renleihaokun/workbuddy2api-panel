// capability_catalog.go 模型能力旗标的静态兜底表与合并规则。
//
// 远端能力永远优先：远端明确下发 true/false、或明确下发空 supportedEfforts，
// 都按远端结果输出；只有字段根本没出现时才查本表。兜底值来自 WorkBuddy 官方
// 客户端 product-config 快照（savedAt 2026-11-20T06:52:05Z，全部可用模型）以及
// 厂商公开模型页（2026-12-24 核对的新模型）。找不到依据的字段保持未知，不猜。
package upstream

// capabilityCap 只记录静态已知为 true 的旗标；false 是零值，不改变默认输出。
// canDisableThinking 只有在 supportsReasoning 为 true 时才有意义。
type capabilityCap struct {
	supportsImages     bool
	supportsReasoning  bool
	supportsToolCall   bool
	onlyReasoning      bool
	canDisableThinking bool
}

func capFull(canDisable bool) capabilityCap {
	return capabilityCap{
		supportsImages: true, supportsReasoning: true, supportsToolCall: true,
		onlyReasoning: true, canDisableThinking: canDisable,
	}
}

func capReasoningTool(canDisable bool) capabilityCap {
	return capabilityCap{supportsImages: true, supportsReasoning: true, supportsToolCall: true, canDisableThinking: canDisable}
}

func capTextReasoningTool(canDisable bool) capabilityCap {
	return capabilityCap{supportsReasoning: true, supportsToolCall: true, canDisableThinking: canDisable}
}

func capImageTool() capabilityCap {
	return capabilityCap{supportsImages: true, supportsToolCall: true}
}

// capabilityFallback 同时服务 CN/global；能力是模型固有属性，不按域拆表。
var capabilityFallback = map[string]capabilityCap{
	// ---- WorkBuddy 2026-11-20 官方客户端快照 ----
	"fast-model":             capFull(false),
	"balanced-model":         capFull(false),
	"deep-model":             capFull(false),
	"hy4-preview-ctrl":       capFull(false),
	"hy4-preview-exp":        capFull(false),
	"hy4-preview-x":          capFull(false),
	"minimax-m2.5":           capFull(false),
	"glm-5.3":                capFull(false),
	"glm-5.3-flash":          capFull(false),
	"glm-5.2":                capFull(true),
	"glm-5.0-turbo":          capFull(false),
	"glm-4.6v":               capFull(false),
	"kimi-k3-1":              capFull(true),
	"kimi-k2.8-preview":      capFull(true),
	"kimi-k2.5":              capFull(false),
	"kimi-k2-thinking":       capFull(false),
	"minimax-m2.7":           capFull(false),
	"glm-4.6":                capReasoningTool(false),
	"deepseek-v4-flash":      capReasoningTool(true),
	"deepseek-v4.1-flash":    capFull(true),
	"deepseek-v4-pro":        capReasoningTool(true),
	"deepseek-v3-2-volc":     capFull(false),
	"deepseek-v3-1-volc":     capImageTool(),
	"deepseek-v3-1-lkeap":    capImageTool(),
	"deepseek-v3-1":          capImageTool(),
	"deepseek-v3-0324-lkeap": capImageTool(),
	"deepseek-r1-0528-lkeap": capImageTool(),
	"kimi-k2-instruct-taiji": capImageTool(),
	"default-1.1":            capFull(false),
	"default-1.2":            capFull(false),
	"hunyuan-2.0-instruct":   capFull(false),
	"hunyuan-chat":           capImageTool(),
	"space-bunny":            capFull(false),
	"step-5-preview":         capFull(false),
	"mimo-v2.6-pro":          capFull(false),
	"minimax-m3.1-flash":     capFull(false),
	"kimi-k3.1-pro":          capFull(false),
	"hy4std":                 capFull(false),
	"hy4free":                capFull(false),
	"hy4flash-free":          capFull(false),
	"hy4flash":               capFull(false),
	"hy4-preview":            capFull(false),
	"hy4-preview-f":          capFull(false),
	"hy3":                    capFull(false),
	"hy3-x":                  capFull(false),
	"hy3-preview":            capFull(false),
	"glm-5.1":                capTextReasoningTool(false),

	// ---- 2026-12 厂商模型页 / models.dev 核对的新模型 ----
	"glm-5.4":                  capReasoningTool(false),
	"glm-5.3-flashx":           capReasoningTool(false),
	"glm-5v-turbo":             capReasoningTool(false),
	"minimax-m4":               capReasoningTool(false),
	"minimax-m4-highspeed":     capReasoningTool(false),
	"minimax-m3":               capReasoningTool(false),
	"deepseek-flash":           capReasoningTool(false),
	"kimi-k3":                  capReasoningTool(false),
	"kimi-k3.1-pro-highspeed":  capReasoningTool(false),
	"kimi-k2.6":                capReasoningTool(false),
	"kimi-k2.7":                capTextReasoningTool(false),
	"kimi-k2.7-code":           capTextReasoningTool(false),
	"kimi-k2.7-code-highspeed": capTextReasoningTool(false),
	"step-5":                   capReasoningTool(false),
	"mimo-v2.6-flash":          capReasoningTool(false),

	// ---- global 域 OpenAI / Google ----
	"gpt-6-astra":      capReasoningTool(false),
	"gpt-6.1-sol":      capReasoningTool(false),
	"gpt-5.6-sol":      capReasoningTool(false),
	"gpt-5.6-terra":    capReasoningTool(false),
	"gpt-5.6-luna":     capReasoningTool(false),
	"gpt-5.5":          capReasoningTool(false),
	"gpt-5.4":          capReasoningTool(false),
	"gpt-5.3-codex":    capReasoningTool(false),
	"gemini-3.5-flash": capReasoningTool(false),
	"gemini-3.6-flash": capReasoningTool(false),
}

// ModelCapabilities 是一次解析后的模型能力：Model 含补齐后的旗标，Efforts/
// DefaultEffort 与同一来源保持一致，避免出现「远端 reasoning=false + 静态档位」。
type ModelCapabilities struct {
	Model         ModelInfo
	Efforts       []string
	DefaultEffort string
}

func capabilityApply(known *CapabilityKnown, value *bool, bit CapabilityKnown, fallback bool) {
	if *known&bit != 0 {
		return
	}
	if fallback {
		*value = true
		*known |= bit
	}
}

// ResolveModelCapabilities 合并远端能力与静态兜底。remoteEfforts/remoteDefault
// 兼容 global 旧探测桶：ModelInfo 没带 CapabilityEfforts 时，非空桶也视为远端
// 明确下发；空数组只有在 ModelInfo 带 CapabilityEfforts 时才算明确为空。
func ResolveModelCapabilities(realm string, mi ModelInfo, remoteEfforts []string, remoteDefault string) ModelCapabilities {
	static := capabilityFallback[mi.ID]
	remoteReasoningKnown := mi.CapabilityKnown&CapabilitySupportsReasoning != 0
	remoteReasoning := mi.SupportsReasoning
	remoteEffortsKnown := mi.CapabilityKnown&CapabilityEfforts != 0
	efforts := mi.Efforts
	defaultEffort := mi.DefaultEffort
	if !remoteEffortsKnown && len(remoteEfforts) > 0 {
		remoteEffortsKnown = true
		efforts = append([]string(nil), remoteEfforts...)
		if defaultEffort == "" {
			defaultEffort = remoteDefault
		}
	}

	capabilityApply(&mi.CapabilityKnown, &mi.SupportsImages, CapabilitySupportsImages, static.supportsImages)
	capabilityApply(&mi.CapabilityKnown, &mi.SupportsToolCall, CapabilitySupportsToolCall, static.supportsToolCall)
	capabilityApply(&mi.CapabilityKnown, &mi.CanDisableThinking, CapabilityCanDisableThinking, static.canDisableThinking)
	capabilityApply(&mi.CapabilityKnown, &mi.OnlyReasoning, CapabilityOnlyReasoning, static.onlyReasoning)

	// 推理旗标和档位一起决定：远端明确 false 时，静态档位/默认档都不能冒出来；
	// 远端明确空数组时也不回落静态档位。
	if remoteReasoningKnown && !remoteReasoning {
		mi.SupportsReasoning = false
		mi.CapabilityKnown |= CapabilitySupportsReasoning
		mi.CanDisableThinking = false
		mi.OnlyReasoning = false
		return ModelCapabilities{Model: mi}
	}
	if !remoteReasoningKnown && static.supportsReasoning {
		mi.SupportsReasoning = true
		mi.CapabilityKnown |= CapabilitySupportsReasoning
	}

	var selected effortCap
	switch {
	case remoteEffortsKnown:
		selected = effortCap{efforts: efforts, defaultEffort: defaultEffort}
	case len(efforts) > 0:
		selected = effortCap{efforts: efforts, defaultEffort: defaultEffort}
	default:
		selected = staticEffortCap(realm, mi.ID)
	}
	if len(selected.efforts) > 0 {
		if mi.CapabilityKnown&CapabilitySupportsReasoning == 0 {
			mi.SupportsReasoning = true
			mi.CapabilityKnown |= CapabilitySupportsReasoning
		}
	}
	if !mi.SupportsReasoning {
		selected = effortCap{}
		mi.CanDisableThinking = false
		mi.OnlyReasoning = false
	}
	if len(selected.efforts) == 0 {
		return ModelCapabilities{Model: mi}
	}
	outEfforts := append([]string(nil), selected.efforts...)
	if selected.defaultEffort != "" && containsEffort(outEfforts, selected.defaultEffort) {
		return ModelCapabilities{Model: mi, Efforts: outEfforts, DefaultEffort: selected.defaultEffort}
	}
	return ModelCapabilities{Model: mi, Efforts: outEfforts}
}
