package providers

import (
	"github.com/k1lgor/g0lite/internal/hook"
	"github.com/k1lgor/g0lite/internal/llm"
)

func installBedrock() {
	llm.Presets["bedrock"] = map[string]any{
		"title":       "Amazon Bedrock",
		"description": "Set the AWS region in the URL, then enter a Bedrock API key",
		"url":         "https://bedrock-runtime.eu-north-1.amazonaws.com/openai/v1",
		"ask":         []any{"url"},
	}
	hook.Before("extensions.llm.models", 0, bedrockModels)
}

// bedrockModels suggests the two GPT-OSS models; Bedrock Runtime has no
// GET /models and other ids can be typed.
func bedrockModels(c *hook.Call) {
	hookProvider(c, func(p *llm.Provider) {
		if p.Name != "bedrock" {
			return
		}
		c.SetResult([]string{"openai.gpt-oss-120b-1:0", "openai.gpt-oss-20b-1:0"})
	})
}
