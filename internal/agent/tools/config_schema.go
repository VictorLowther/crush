package tools

import (
	"context"
	_ "embed"

	"charm.land/fantasy"
	"github.com/charmbracelet/crush/internal/config"
)

const ConfigSchemaToolName = "config_schema"

//go:embed config_schema.md
var configSchemaDescription string

type ConfigSchemaParams struct{}

func NewConfigSchemaTool() fantasy.AgentTool {
	return fantasy.NewAgentTool(
		ConfigSchemaToolName,
		configSchemaDescription,
		func(ctx context.Context, params ConfigSchemaParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			return fantasy.NewTextResponse(string(config.GenerateConfigSchema())), nil
		},
	)
}
