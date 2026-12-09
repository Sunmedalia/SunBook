package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// LoadSkillTool allows the agent to load an enabled workspace or user skill's
// full SKILL.md instructions on demand without relaxing workspace PathGuard.
type LoadSkillTool struct{}

func (LoadSkillTool) Name() string { return "load_skill" }
func (LoadSkillTool) Kind() string { return "read" }
func (LoadSkillTool) ReadOnly() bool {
	return true
}
func (LoadSkillTool) Description() string {
	return "Load the full instructions and bundled file list of an enabled skill by name/ID (progressive disclosure)."
}
func (LoadSkillTool) Schema() json.RawMessage {
	return json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {
      "type": "string",
      "description": "Skill ID or name from the Available Skills catalog."
    }
  },
  "required": ["name"],
  "additionalProperties": false
}`)
}

func (LoadSkillTool) Execute(ctx context.Context, ec *ExecContext, raw json.RawMessage) ToolOutput {
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return ToolOutput{IsError: true, Title: "load_skill", Text: fmt.Sprintf("invalid arguments: %v", err)}
	}
	name := strings.TrimSpace(args.Name)
	if name == "" {
		return ToolOutput{IsError: true, Title: "load_skill", Text: "skill name is required"}
	}
	if ec == nil || ec.LoadSkill == nil {
		return ToolOutput{IsError: true, Title: "load_skill " + name, Text: "skill loader is not configured in this session"}
	}
	body, err := ec.LoadSkill(ctx, name)
	if err != nil {
		return ToolOutput{IsError: true, Title: "load_skill " + name, Text: err.Error()}
	}
	shaped, spill := ShapeOutput(body, ec.ScratchDir, "skill-"+name, 32*1024)
	return ToolOutput{
		Title:     "load_skill " + name,
		Text:      shaped,
		SpillPath: spill,
	}
}
