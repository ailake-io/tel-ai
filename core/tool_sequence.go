package tel

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

func resolveToolSequenceArguments(raw json.RawMessage, input string, outputs []json.RawMessage) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	resolved, err := resolveToolSequenceValue(value, input, outputs)
	if err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(resolved)
	if err != nil {
		return nil, err
	}
	return encoded, nil
}

func resolveToolSequenceValue(value any, input string, outputs []json.RawMessage) (any, error) {
	switch value := value.(type) {
	case map[string]any:
		if len(value) == 1 {
			if reference, ok := value["$ref"].(string); ok {
				return resolveToolSequenceReference(reference, input, outputs)
			}
		}
		resolved := make(map[string]any, len(value))
		for key, child := range value {
			value, err := resolveToolSequenceValue(child, input, outputs)
			if err != nil {
				return nil, err
			}
			resolved[key] = value
		}
		return resolved, nil
	case []any:
		resolved := make([]any, len(value))
		for index, child := range value {
			item, err := resolveToolSequenceValue(child, input, outputs)
			if err != nil {
				return nil, err
			}
			resolved[index] = item
		}
		return resolved, nil
	default:
		return value, nil
	}
}

func resolveToolSequenceReference(reference, input string, outputs []json.RawMessage) (any, error) {
	if reference == "input" {
		return input, nil
	}
	parts := strings.Split(reference, ".")
	if len(parts) != 3 || parts[0] != "steps" || (parts[2] != "output" && parts[2] != "output_text") {
		return nil, fmt.Errorf("unsupported reference %q", reference)
	}
	index, err := strconv.Atoi(parts[1])
	if err != nil || index < 0 || index >= len(outputs) {
		return nil, fmt.Errorf("reference %q must point to an earlier completed sequence step", reference)
	}
	if parts[2] == "output_text" {
		return string(outputs[index]), nil
	}
	var output any
	if err := json.Unmarshal(outputs[index], &output); err != nil {
		return nil, fmt.Errorf("decode output for %q: %w", reference, err)
	}
	return output, nil
}
