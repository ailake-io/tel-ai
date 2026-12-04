package tel

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

func TestAgentLoadsSkillOnDemandAndRestrictsReferences(t *testing.T) {
	root := t.TempDir()
	skillDir := filepath.Join(root, "summarize")
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: summarize\ndescription: Summarize reports.\n---\nUse concise bullets.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "style.md"), []byte("Use direct language."), 0o600); err != nil {
		t.Fatal(err)
	}
	skills, err := LoadSkills(root)
	if err != nil || len(skills) != 1 {
		t.Fatalf("skill discovery failed: skills=%+v err=%v", skills, err)
	}
	provider := &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}}
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: provider, MaxSteps: 2, MaxOutputTokens: 10,
		Timeout: time.Second, Skills: skills,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(agent.config.Instructions, "summarize: Summarize reports.") {
		t.Fatalf("skill catalog not added to instructions: %s", agent.config.Instructions)
	}
	output, err := agent.tools["activate_skill"].Execute(context.Background(), json.RawMessage(`{"skill":"summarize","resource":"references/style.md"}`))
	if err != nil || string(output) != `"Use direct language."` {
		t.Fatalf("failed to activate skill reference: output=%s err=%v", output, err)
	}
	if _, err := skills[0].ReadResource("../../outside"); err == nil {
		t.Fatal("expected traversal outside skill directory to fail")
	}
}
