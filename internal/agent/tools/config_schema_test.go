package tools

import (
	"encoding/json"
	"testing"

	"github.com/charmbracelet/crush/internal/config"
	"github.com/stretchr/testify/require"
)

func TestNewConfigSchemaTool(t *testing.T) {
	t.Parallel()

	tool := NewConfigSchemaTool()
	require.NotNil(t, tool)
	require.Equal(t, ConfigSchemaToolName, tool.Info().Name)
}

func TestGenerateConfigSchema_ReturnsValidJSON(t *testing.T) {
	t.Parallel()

	schema := config.GenerateConfigSchema()
	require.NotEmpty(t, schema)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(schema, &parsed))

	// Verify top-level schema fields.
	require.Contains(t, parsed, "$schema")
	require.Contains(t, parsed, "$defs")

	// The root references Config definition; verify it has properties.
	defs, ok := parsed["$defs"].(map[string]any)
	require.True(t, ok, "schema should have $defs")

	cfg, ok := defs["Config"].(map[string]any)
	require.True(t, ok, "$defs should have Config")

	_, ok = cfg["properties"].(map[string]any)
	require.True(t, ok, "Config should have properties")
}

func TestGenerateConfigSchema_HasExpectedProperties(t *testing.T) {
	t.Parallel()

	schema := config.GenerateConfigSchema()

	var parsed map[string]any
	require.NoError(t, json.Unmarshal(schema, &parsed))

	defs := parsed["$defs"].(map[string]any)
	cfg := defs["Config"].(map[string]any)
	props := cfg["properties"].(map[string]any)

	for _, key := range []string{"providers", "mcp", "lsp", "options", "tools"} {
		require.Contains(t, props, key, "schema should have %s property", key)
	}
}
