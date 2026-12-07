package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPackAndVerifyAgentBundle(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "agent.yaml")
	if err := os.WriteFile(config, []byte("version: 1\nmodel: test\ninstructions: Be concise.\nprovider:\n  type: openai-compatible\n  base_url: http://localhost/v1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	assetDir := filepath.Join(dir, "skills", "lookup")
	if err := os.MkdirAll(assetDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetDir, "SKILL.md"), []byte("# Lookup"), 0600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "agent.telpack")
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(old) })
	if err := packAgent([]string{"--config", "agent.yaml", "--output", output, "--include", "skills"}); err != nil {
		t.Fatal(err)
	}
	if err := verifyBundle([]string{output}); err != nil {
		t.Fatal(err)
	}
	archive, err := zip.OpenReader(output)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	var got bundleMetadata
	for _, f := range archive.File {
		if f.Name == bundleManifest {
			r, e := f.Open()
			if e != nil {
				t.Fatal(e)
			}
			e = json.NewDecoder(r).Decode(&got)
			_ = r.Close()
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	if got.Config != "agent.yaml" || len(got.Files) != 2 {
		t.Fatalf("manifest = %+v", got)
	}
}

func TestVerifyBundleRejectsTamperedPayload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tampered.telpack")
	meta := bundleMetadata{Format: "tel-agent-bundle", Version: 1, Config: "agent.json", Files: []bundleEntry{{Path: "agent.json", SHA256: "not-the-hash", Size: 2}}}
	manifest, _ := json.Marshal(meta)
	var buffer bytes.Buffer
	w := zip.NewWriter(&buffer)
	for name, data := range map[string][]byte{"agent.json": []byte("{}"), bundleManifest: manifest} {
		entry, _ := w.Create(name)
		_, _ = entry.Write(data)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buffer.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyBundle([]string{path}); err == nil {
		t.Fatal("tampered payload passed verification")
	}
}
