package channelcall

import (
	"encoding/json"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"strings"
)

var (
	topicRoutingConfigKeys  = []string{"agent_group_topics", "group_topics", "topic_routing"}
	threadRoutingConfigKeys = []string{"thread_routing"}
)

// TargetOverride derives a routing hint from this contribution. Configuration
// shared with a different threaded contribution cannot override its target.
func TargetOverride(it channel.Item, ext *extension.Extension, raw json.RawMessage) *channel.TargetOverride {
	var cfg map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &cfg)
	}
	ov, decided := extensionConfigTargetOverride(ext.Schema, cfg)
	if decided {
		if ov == nil {
			return nil
		}
		if !it.Capabilities.Threads && ext.Manifest != nil {
			for _, other := range ext.Manifest.Channels() {
				if other.Capabilities.Threads {
					return nil
				}
			}
		}
		return ov
	}
	if it.Capabilities.Threads {
		return &channel.TargetOverride{Mode: channel.TargetOverrideThreads}
	}
	return nil
}

func extensionConfigTargetOverride(schema *extension.Schema, cfg map[string]any) (*channel.TargetOverride, bool) {
	declared := map[string]bool{}
	if schema != nil {
		for _, f := range schema.Fields {
			declared[f.Name] = true
		}
	}
	decided := false
	for _, key := range topicRoutingConfigKeys {
		val, inCfg := cfg[key]
		if !inCfg && !declared[key] {
			continue
		}
		decided = true
		if inCfg && routingConfigValueActive(val) {
			return &channel.TargetOverride{Mode: channel.TargetOverrideTopics}, true
		}
	}
	for _, key := range threadRoutingConfigKeys {
		val, inCfg := cfg[key]
		if !inCfg && !declared[key] {
			continue
		}
		decided = true
		if inCfg && routingConfigValueActive(val) {
			return &channel.TargetOverride{Mode: channel.TargetOverrideThreads}, true
		}
	}
	return nil, decided
}

func routingConfigValueActive(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case string:
		s := strings.ToLower(strings.TrimSpace(x))
		return s != "" && s != "off" && s != "none" && s != "disabled" && s != "false" && s != "channel_default"
	case []any:
		for _, item := range x {
			switch it := item.(type) {
			case string:
				if strings.TrimSpace(it) != "" {
					return true
				}
			default:
				if routingConfigValueActive(it) {
					return true
				}
			}
		}
		return false
	case map[string]any:
		if en, ok := x["enabled"].(bool); ok {
			return en
		}
		if mode, ok := x["mode"].(string); ok {
			return routingConfigValueActive(mode)
		}
		return len(x) > 0
	default:
		return false
	}
}
