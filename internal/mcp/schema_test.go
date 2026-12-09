package mcp

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/bura-io/bura-mcp/internal/crd"
)

func TestBuildInputSchema(t *testing.T) {
	required := true
	params := []crd.Parameter{
		{Name: "chart_path", Type: crd.ParameterTypeString, Description: "Path to the chart", Required: &required, EnvVar: "CHART_PATH"},
		{Name: "strict", Type: crd.ParameterTypeBoolean, Description: "Fail on warnings", Default: strPtr("false"), EnvVar: "STRICT"},
		{Name: "timeout", Type: crd.ParameterTypeInteger, Description: "Retry budget", Default: strPtr("300"), EnvVar: "TIMEOUT"},
	}

	raw, err := BuildInputSchema(params)
	if err != nil {
		t.Fatalf("BuildInputSchema: %v", err)
	}

	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("unmarshal schema: %v", err)
	}
	if schema["type"] != "object" {
		t.Errorf("type = %v, want object", schema["type"])
	}
	if schema["additionalProperties"] != false {
		t.Errorf("additionalProperties = %v, want false", schema["additionalProperties"])
	}

	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties missing: %v", schema["properties"])
	}
	chartPath, ok := props["chart_path"].(map[string]any)
	if !ok {
		t.Fatalf("chart_path property missing")
	}
	if chartPath["type"] != "string" || chartPath["description"] != "Path to the chart" {
		t.Errorf("chart_path property = %v", chartPath)
	}
	strict, _ := props["strict"].(map[string]any)
	if strict["type"] != "boolean" || strict["default"] != false {
		t.Errorf("strict property = %v, want boolean with default false", strict)
	}
	timeout, _ := props["timeout"].(map[string]any)
	if timeout["type"] != "integer" {
		t.Errorf("timeout type = %v, want integer", timeout["type"])
	}
	// The integer default must be a JSON number, not a string.
	if def, ok := timeout["default"].(float64); !ok || def != 300 {
		t.Errorf("timeout default = %v (%T), want the number 300", timeout["default"], timeout["default"])
	}

	req, ok := schema["required"].([]any)
	if !ok || len(req) != 1 || req[0] != "chart_path" {
		t.Errorf("required = %v, want [chart_path]", schema["required"])
	}
}

func TestBuildInputSchemaEmpty(t *testing.T) {
	raw, err := BuildInputSchema(nil)
	if err != nil {
		t.Fatalf("BuildInputSchema(nil): %v", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if schema["type"] != "object" {
		t.Errorf("type = %v, want object", schema["type"])
	}
	if _, hasRequired := schema["required"]; hasRequired {
		t.Error("required present for a parameter-less schema")
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok || len(props) != 0 {
		t.Errorf("properties = %v, want empty object", schema["properties"])
	}
}

func TestBuildInputSchemaErrors(t *testing.T) {
	cases := []struct {
		name   string
		params []crd.Parameter
		want   string
	}{
		{"unsupported type", []crd.Parameter{{Name: "a", Type: "float", Description: "d", EnvVar: "A"}}, "unsupported parameter type"},
		{"duplicate name", []crd.Parameter{
			{Name: "a", Type: "string", Description: "d", EnvVar: "A"},
			{Name: "a", Type: "string", Description: "d", EnvVar: "B"},
		}, "duplicate parameter"},
		{"empty name", []crd.Parameter{{Name: " ", Type: "string", Description: "d", EnvVar: "A"}}, "must not be empty"},
		{"unparseable integer default", []crd.Parameter{{Name: "a", Type: "integer", Description: "d", Default: strPtr("many"), EnvVar: "A"}}, "not a valid integer"},
		{"unparseable boolean default", []crd.Parameter{{Name: "a", Type: "boolean", Description: "d", Default: strPtr("maybe"), EnvVar: "A"}}, "not a valid boolean"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildInputSchema(tc.params)
			if err == nil {
				t.Fatal("BuildInputSchema = nil error, want error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not mention %q", err, tc.want)
			}
		})
	}
}

func strPtr(s string) *string { return &s }
