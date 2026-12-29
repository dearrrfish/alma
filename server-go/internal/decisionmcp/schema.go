package decisionmcp

import (
	"encoding/json"
	"fmt"

	"github.com/yetone/alma/server-go/internal/decision"
)

const ToolName = "ask_human"

const toolDescription = `Ask a person in Alma for a decision or missing information. Provide a short title and a clear question. Offer options for choices and put relevant plain text, code or commands in context. Omit secrets.
Only answered carries a person's explicit answer. For cancelled, stop the dependent action. For timeout, treat any default option as a suggestion only. Neither state grants permission. Keep existing approval checks even for answered.
A tool error may occur after the question was queued. Do not retry automatically.`

func inputSchema() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{
		"type":"object", "additionalProperties":false, "required":["title","question"],
		"properties":{
			"title":{"type":"string","minLength":1},
			"question":{"type":"string","minLength":1},
			"context":{"type":"string","description":"Optional details, initially collapsed."},
			"options":{"type":"array","default":[],"description":"Use unique option IDs.","items":{
				"type":"object","additionalProperties":false,"required":["id","label"],
				"properties":{
					"id":{"type":"string","minLength":1},
					"label":{"type":"string","minLength":1},
					"description":{"type":"string"}
				}
			}},
			"multi_select":{"type":"boolean","default":false},
			"allow_free_text":{"type":"boolean","default":true,"description":"Provide at least one option when false."},
			"source_agent":{"type":"string","description":"Optional display hint."},
			"session_id":{"type":"string","description":"Optional session hint."},
			"timeout_sec":{"type":"integer","minimum":1,"maximum":%d,"default":%d},
			"default_option_id":{"type":"string","description":"An existing option ID to suggest on timeout only."}
		}
	}`, decision.MaxTimeoutSec, decision.DefaultTimeoutSec))
}

func outputSchema() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{
		"type":"object", "additionalProperties":false,
		"required":["status","selected_option_ids","free_text","responded_at"],
		"properties":{
			"status":{"type":"string","enum":[%q,%q,%q]},
			"selected_option_ids":{"type":"array","items":{"type":"string"},"uniqueItems":true},
			"free_text":{"type":"string"},
			"responded_at":{"type":"string","format":"date-time","description":"Server completion time in UTC."}
		}
	}`, decision.StatusAnswered, decision.StatusCancelled, decision.StatusTimeout))
}
