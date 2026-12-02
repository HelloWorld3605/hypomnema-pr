// Package opencodefree is what the model gateway sends OpenCode's free models and how it reads their answer (issue
// #1706): the request the free tier answers only from OpenCode's own CLI, and the answer brought back to what the
// caller asked for. It is learned from OmniRoute (https://github.com/diegosouzapw/OmniRoute at 73b23ce051, MIT) and
// 9Router (https://github.com/decolua/9router at 5ae63d2, MIT); see third_party/omniroute/NOTICE and
// third_party/9router/NOTICE.
//
// cli.json is copied verbatim from OmniRoute's open-sse/executors/opencodeCliPrompt.ts (OPENCODE_CLI_PROMPT_TEMPLATE
// and OPENCODE_CLI_TOOLS), which carries this notice:
//
//	MIT License
//
//	Copyright (c) 2026 diegosouzapw
//
//	Permission is hereby granted, free of charge, to any person obtaining a copy
//	of this software and associated documentation files (the "Software"), to deal
//	in the Software without restriction, including without limitation the rights
//	to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
//	copies of the Software, and to permit persons to whom the Software is
//	furnished to do so, subject to the following conditions:
//
//	The above copyright notice and this permission notice shall be included in all
//	copies or substantial portions of the Software.
//
//	THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
//	IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
//	FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
//	AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
//	LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
//	OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
//	SOFTWARE.
package opencodefree

import (
	_ "embed"
	"encoding/json"
	"strings"
	"time"
)

//go:embed cli.json
var cliJSON []byte

// cli is OpenCode's CLI build-agent system prompt, with {{MODEL}} and {{DATE}} to fill, and the CLI's tools, each
// kept as OmniRoute copied it (key order included).
var cli = func() struct {
	Prompt string            `json:"prompt"`
	Tools  []json.RawMessage `json:"tools"`
} {
	var c struct {
		Prompt string            `json:"prompt"`
		Tools  []json.RawMessage `json:"tools"`
	}

	if err := json.Unmarshal(cliJSON, &c); err != nil || c.Prompt == "" || len(c.Tools) == 0 {
		panic("opencodefree: cli.json is not the CLI's prompt and tools")
	}

	return c
}()

// Prompt is OpenCode's CLI build-agent system prompt for a model on a day: the model's name without an opencode
// provider's prefix and the day as JavaScript's Date.toDateString writes it (OmniRoute opencodeFreeTierContract.ts
// canonicalOpencodeSystemPrompt).
func Prompt(model string, now time.Time) string {
	if provider, name, ok := strings.Cut(model, "/"); ok && strings.HasPrefix(provider, "opencode") {
		model = name
	}

	return strings.NewReplacer("{{MODEL}}", model, "{{DATE}}", now.Format("Mon Jan 02 2006")).Replace(cli.Prompt)
}

// cliTool is one CLI tool, as OmniRoute keeps it: the function shape of OpenAI's chat.
type cliTool struct {
	name string
	raw  json.RawMessage
}

// cliTools are the CLI's tools with their names.
var cliTools = func() []cliTool {
	out := make([]cliTool, 0, len(cli.Tools))

	for _, raw := range cli.Tools {
		var tool struct {
			Function struct {
				Name string `json:"name"`
			} `json:"function"`
		}

		if err := json.Unmarshal(raw, &tool); err != nil || tool.Function.Name == "" {
			panic("opencodefree: a CLI tool in cli.json has no name")
		}

		out = append(out, cliTool{name: tool.Function.Name, raw: raw})
	}

	return out
}()
