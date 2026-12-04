package tel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

const maxSkillMetadataBytes = 65536
const maxSkillContentBytes = 256_000

// Skill is a discovered Agent Skill. Discovery reads only its YAML frontmatter;
// instructions and referenced text files are loaded on activation.
type Skill struct {
	Name        string
	Description string
	Path        string
}

// LoadSkills discovers immediate child directories containing SKILL.md files.
func LoadSkills(directory string) ([]Skill, error) {
	root, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("read skills directory: %w", err)
	}
	var skills []Skill
	seen := make(map[string]struct{})
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		path := filepath.Join(root, entry.Name(), "SKILL.md")
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("skill %q must contain a regular SKILL.md file", entry.Name())
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolve skill %q: %w", entry.Name(), err)
		}
		dir, err := filepath.EvalSymlinks(filepath.Join(root, entry.Name()))
		if err != nil || !withinPath(dir, resolved) {
			return nil, fmt.Errorf("skill %q escapes its directory", entry.Name())
		}
		name, description, err := readSkillMetadata(resolved)
		if err != nil {
			return nil, fmt.Errorf("read skill %q metadata: %w", entry.Name(), err)
		}
		if name != entry.Name() {
			return nil, fmt.Errorf("skill name %q must match its directory %q", name, entry.Name())
		}
		if _, exists := seen[name]; exists {
			return nil, fmt.Errorf("duplicate skill name %q", name)
		}
		seen[name] = struct{}{}
		skills = append(skills, Skill{Name: name, Description: description, Path: resolved})
	}
	return skills, nil
}

func readSkillMetadata(path string) (name, description string, err error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, maxSkillMetadataBytes))
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return "", "", errors.New("SKILL.md must start with YAML frontmatter")
	}
	closed := false
	var descriptionBlock []string
	descriptionStyle := byte(0)
	collectingDescription := false
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			closed = true
			break
		}
		if collectingDescription {
			if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
				descriptionBlock = append(descriptionBlock, strings.TrimSpace(line))
				continue
			}
			collectingDescription = false
			description = finishYAMLBlock(descriptionBlock, descriptionStyle)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "name":
			name = parseYAMLString(value)
		case "description":
			if value == ">" || value == ">-" || value == ">+" || value == "|" || value == "|-" || value == "|+" {
				collectingDescription = true
				descriptionStyle = value[0]
				descriptionBlock = nil
			} else {
				description = parseYAMLString(value)
			}
		}
	}
	if collectingDescription {
		description = finishYAMLBlock(descriptionBlock, descriptionStyle)
	}
	if !closed || name == "" || strings.TrimSpace(description) == "" {
		return "", "", errors.New("frontmatter needs name and description")
	}
	if !validSkillName(name) {
		return "", "", fmt.Errorf("skill name %q must contain lowercase letters, numbers, and single hyphens only", name)
	}
	if len([]rune(description)) > 1024 {
		return "", "", errors.New("skill description exceeds 1024 characters")
	}
	return name, description, nil
}

func parseYAMLString(value string) string {
	value = stripYAMLComment(value)
	if len(value) >= 2 && value[0] == '"' && value[len(value)-1] == '"' {
		var decoded string
		if json.Unmarshal([]byte(value), &decoded) == nil {
			return decoded
		}
	}
	if len(value) >= 2 && value[0] == '\'' && value[len(value)-1] == '\'' {
		return strings.ReplaceAll(value[1:len(value)-1], "''", "'")
	}
	return strings.TrimSpace(value)
}

func stripYAMLComment(value string) string {
	var quote byte
	escaped := false
	for i := 0; i < len(value); i++ {
		char := value[i]
		if quote == '"' {
			if escaped {
				escaped = false
				continue
			}
			if char == '\\' {
				escaped = true
			} else if char == '"' {
				quote = 0
			}
			continue
		}
		if quote == '\'' {
			if char == '\'' {
				if i+1 < len(value) && value[i+1] == '\'' {
					i++
				} else {
					quote = 0
				}
			}
			continue
		}
		if char == '"' || char == '\'' {
			quote = char
			continue
		}
		if char == '#' && i > 0 && (value[i-1] == ' ' || value[i-1] == '\t') {
			return strings.TrimSpace(value[:i])
		}
	}
	return strings.TrimSpace(value)
}

func finishYAMLBlock(lines []string, style byte) string {
	if style == '|' {
		return strings.TrimSpace(strings.Join(lines, "\n"))
	}
	var paragraphs []string
	var words []string
	flush := func() {
		if len(words) > 0 {
			paragraphs = append(paragraphs, strings.Join(words, " "))
			words = nil
		}
	}
	for _, line := range lines {
		if line == "" {
			flush()
		} else {
			words = append(words, line)
		}
	}
	flush()
	return strings.Join(paragraphs, "\n\n")
}

func validSkillName(name string) bool {
	runes := []rune(name)
	if len(runes) == 0 || len(runes) > 64 || runes[0] == '-' || runes[len(runes)-1] == '-' {
		return false
	}
	previousHyphen := false
	for _, r := range runes {
		if r == '-' {
			if previousHyphen {
				return false
			}
			previousHyphen = true
			continue
		}
		if !unicode.IsLower(r) && !unicode.IsDigit(r) {
			return false
		}
		previousHyphen = false
	}
	return true
}

// Instructions reads the full SKILL.md only when the caller activates it.
func (s Skill) Instructions() (string, error) {
	content, err := os.ReadFile(s.Path)
	if err != nil {
		return "", err
	}
	if len(content) > maxSkillContentBytes {
		return "", fmt.Errorf("skill %q exceeds the %d-byte load limit", s.Name, maxSkillContentBytes)
	}
	return string(content), nil
}

// ReadResource loads a text file confined to this skill directory.
func (s Skill) ReadResource(relative string) (string, error) {
	if filepath.IsAbs(relative) {
		return "", errors.New("skill resource path must be relative")
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(s.Path))
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(root, relative))
	if err != nil {
		return "", err
	}
	if target == root || !withinPath(root, target) {
		return "", errors.New("skill resource must stay inside its skill directory")
	}
	content, err := os.ReadFile(target)
	if err != nil {
		return "", err
	}
	if len(content) > maxSkillContentBytes {
		return "", fmt.Errorf("skill resource exceeds the %d-byte load limit", maxSkillContentBytes)
	}
	return string(content), nil
}

func withinPath(root, path string) bool {
	relative, err := filepath.Rel(root, path)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

func newSkillTool(skills []Skill) (Tool, error) {
	if len(skills) == 0 {
		return Tool{}, errors.New("at least one skill is required")
	}
	names := make([]string, 0, len(skills))
	byName := make(map[string]Skill, len(skills))
	for _, skill := range skills {
		if skill.Name == "" || skill.Description == "" {
			return Tool{}, errors.New("skill name and description are required")
		}
		if _, exists := byName[skill.Name]; exists {
			return Tool{}, fmt.Errorf("duplicate skill name %q", skill.Name)
		}
		names = append(names, skill.Name)
		byName[skill.Name] = skill
	}
	encodedNames, _ := json.Marshal(names)
	schema, _ := json.Marshal(map[string]any{
		"type": "object", "properties": map[string]any{
			"skill":    map[string]any{"type": "string", "enum": json.RawMessage(encodedNames)},
			"resource": map[string]any{"type": "string"},
		},
		"required": []string{"skill"}, "additionalProperties": false,
	})
	return Tool{
		Name: "activate_skill", Description: "Load full instructions or a relative reference file for a relevant skill.",
		InputSchema: schema,
		Execute: func(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
			var request struct {
				Skill    string `json:"skill"`
				Resource string `json:"resource"`
			}
			if err := json.NewDecoder(bytes.NewReader(input)).Decode(&request); err != nil {
				return nil, fmt.Errorf("decode skill activation: %w", err)
			}
			selected, exists := byName[request.Skill]
			if !exists {
				return nil, fmt.Errorf("unknown skill %q", request.Skill)
			}
			var content string
			var err error
			if request.Resource != "" {
				content, err = selected.ReadResource(request.Resource)
			} else {
				content, err = selected.Instructions()
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(content)
		},
	}, nil
}
