// Package mcp wires BuraRunTask custom resources into a Model Context
// Protocol server: tool discovery, argument validation, workspace claim
// resolution, progress notifications and transport setup.
package mcp

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/bura-io/bura-mcp/internal/crd"
)

// BuildInputSchema renders a task's parameter list as the JSON Schema
// document used for the MCP tool's inputSchema. Parameter types map onto
// JSON Schema types (string, integer, boolean); CRD defaults are carried
// through in their schema-typed form; unknown arguments are rejected by the
// tool handler, which the schema reflects via additionalProperties: false.
func BuildInputSchema(params []crd.Parameter) (json.RawMessage, error) {
	properties := make(map[string]any, len(params))
	var required []string
	seen := make(map[string]bool, len(params))
	for _, p := range params {
		if seen[p.Name] {
			return nil, fmt.Errorf("duplicate parameter %q", p.Name)
		}
		seen[p.Name] = true
		if strings.TrimSpace(p.Name) == "" {
			return nil, fmt.Errorf("parameter name must not be empty")
		}
		jsonType, err := jsonSchemaType(p.Type)
		if err != nil {
			return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
		}
		prop := map[string]any{
			"type":        jsonType,
			"description": p.Description,
		}
		if p.Default != nil {
			value, err := schemaDefault(p)
			if err != nil {
				return nil, fmt.Errorf("parameter %q: %w", p.Name, err)
			}
			prop["default"] = value
		}
		properties[p.Name] = prop
		if p.IsRequired() {
			required = append(required, p.Name)
		}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           properties,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return json.Marshal(schema)
}

func jsonSchemaType(paramType string) (string, error) {
	switch paramType {
	case crd.ParameterTypeString:
		return "string", nil
	case crd.ParameterTypeInteger:
		return "integer", nil
	case crd.ParameterTypeBoolean:
		return "boolean", nil
	default:
		return "", fmt.Errorf("unsupported parameter type %q: must be one of string, integer, boolean", paramType)
	}
}

// schemaDefault converts a CRD string default into the value matching the
// parameter's declared JSON Schema type.
func schemaDefault(p crd.Parameter) (any, error) {
	switch p.Type {
	case crd.ParameterTypeString:
		return *p.Default, nil
	case crd.ParameterTypeInteger:
		n, err := strconv.ParseInt(strings.TrimSpace(*p.Default), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("default %q is not a valid integer", *p.Default)
		}
		return n, nil
	case crd.ParameterTypeBoolean:
		b, err := strconv.ParseBool(strings.TrimSpace(*p.Default))
		if err != nil {
			return nil, fmt.Errorf("default %q is not a valid boolean", *p.Default)
		}
		return b, nil
	default:
		return nil, fmt.Errorf("unsupported parameter type %q", p.Type)
	}
}
