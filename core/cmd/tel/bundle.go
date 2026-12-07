package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	bundleManifest = "tel.bundle.json"
	maxBundleBytes = 128 << 20
)

type bundleEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type bundleMetadata struct {
	Format  string        `json:"format"`
	Version int           `json:"version"`
	Config  string        `json:"config"`
	Files   []bundleEntry `json:"files"`
}

type includeFlags []string

func (f *includeFlags) String() string         { return strings.Join(*f, ",") }
func (f *includeFlags) Set(value string) error { *f = append(*f, value); return nil }

func packAgent(args []string) error {
	flags := flag.NewFlagSet("tel pack", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	config := flags.String("config", "", "agent definition (.yaml, .yml, or .json)")
	output := flags.String("output", "", "output .telpack file")
	var includes includeFlags
	flags.Var(&includes, "include", "file or directory to include (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *config == "" || *output == "" {
		return errors.New("usage: tel pack --config <agent.yaml|agent.json> --output <agent.telpack> [--include <file-or-directory> ...]")
	}
	outputAbs, err := filepath.Abs(*output)
	if err != nil {
		return err
	}
	configAbs, err := filepath.Abs(*config)
	if err != nil {
		return err
	}
	if outputAbs == configAbs {
		return errors.New("bundle output cannot overwrite the agent config")
	}
	if _, err := readAgentFileConfig(*config); err != nil {
		return fmt.Errorf("validate agent config: %w", err)
	}
	configBytes, err := os.ReadFile(*config)
	if err != nil {
		return err
	}
	configName := "agent" + strings.ToLower(filepath.Ext(*config))
	files := map[string][]byte{configName: configBytes}
	for _, include := range includes {
		clean := filepath.Clean(include)
		if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
			return fmt.Errorf("include path must be within the current directory: %q", include)
		}
		includeAbs, err := filepath.Abs(clean)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(includeAbs, outputAbs)
		if err != nil {
			return err
		}
		if rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
			return errors.New("bundle output cannot be inside an included path")
		}
		if err := collectBundleFiles(files, clean); err != nil {
			return err
		}
	}
	if len(files) > 4096 {
		return errors.New("bundle cannot contain more than 4096 files")
	}
	entries := make([]bundleEntry, 0, len(files))
	for name, data := range files {
		path := name
		if name != configName {
			path = filepath.ToSlash(filepath.Join("assets", name))
		}
		sum := sha256.Sum256(data)
		entries = append(entries, bundleEntry{Path: path, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	meta := bundleMetadata{Format: "tel-agent-bundle", Version: 1, Config: configName, Files: entries}
	manifest, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(*output), 0755); err != nil {
		return err
	}
	file, err := os.Create(*output)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(file)
	for _, entry := range entries {
		key := strings.TrimPrefix(entry.Path, "assets/")
		if entry.Path == configName {
			key = configName
		}
		if err := writeZipFile(zw, entry.Path, files[key]); err != nil {
			_ = zw.Close()
			_ = file.Close()
			return err
		}
	}
	if err := writeZipFile(zw, bundleManifest, manifest); err != nil {
		_ = zw.Close()
		_ = file.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "created %s (%d files)\n", *output, len(entries))
	return nil
}

func collectBundleFiles(files map[string][]byte, source string) error {
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("bundle input cannot be a symlink: %s", source)
	}
	if info.IsDir() {
		return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.Type()&os.ModeSymlink != 0 {
				return fmt.Errorf("bundle input cannot contain symlinks: %s", path)
			}
			if entry.IsDir() {
				return nil
			}
			return addBundleFile(files, path)
		})
	}
	return addBundleFile(files, source)
}

func addBundleFile(files map[string][]byte, source string) error {
	name := filepath.Clean(source)
	if _, exists := files[name]; exists {
		return fmt.Errorf("duplicate bundle path: %s", name)
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	total := int64(len(data))
	for _, existing := range files {
		total += int64(len(existing))
	}
	if total > maxBundleBytes {
		return fmt.Errorf("bundle exceeds %d MiB", maxBundleBytes>>20)
	}
	files[name] = data
	return nil
}

func writeZipFile(zw *zip.Writer, name string, data []byte) error {
	header := &zip.FileHeader{Name: name, Method: zip.Deflate}
	header.SetModTime(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC))
	header.SetMode(0644)
	w, err := zw.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func verifyBundle(args []string) error {
	flags := flag.NewFlagSet("tel bundle verify", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("usage: tel bundle verify <agent.telpack>")
	}
	archive, err := zip.OpenReader(flags.Arg(0))
	if err != nil {
		return fmt.Errorf("open bundle: %w", err)
	}
	defer archive.Close()
	var metadata *zip.File
	for _, file := range archive.File {
		if file.Name == bundleManifest {
			if metadata != nil {
				return errors.New("bundle has duplicate manifest")
			}
			metadata = file
		}
	}
	if metadata == nil {
		return errors.New("bundle manifest is missing")
	}
	if metadata.UncompressedSize64 > 1<<20 {
		return errors.New("bundle manifest exceeds 1 MiB")
	}
	manifestReader, err := metadata.Open()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(manifestReader, 1<<20))
	_ = manifestReader.Close()
	if err != nil {
		return err
	}
	var meta bundleMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return fmt.Errorf("decode bundle manifest: %w", err)
	}
	if meta.Format != "tel-agent-bundle" || meta.Version != 1 {
		return errors.New("unsupported agent bundle format or version")
	}
	seen := map[string]bool{}
	archiveFiles := map[string]*zip.File{}
	for _, f := range archive.File {
		if archiveFiles[f.Name] != nil {
			return fmt.Errorf("bundle contains duplicate ZIP path %q", f.Name)
		}
		archiveFiles[f.Name] = f
	}
	if meta.Config == "" {
		return errors.New("bundle config path is missing")
	}
	var total int64
	for _, entry := range meta.Files {
		if entry.Path == "" || filepath.IsAbs(entry.Path) || filepath.Clean(entry.Path) != entry.Path || strings.HasPrefix(entry.Path, "..") || seen[entry.Path] {
			return fmt.Errorf("invalid or duplicate bundle path %q", entry.Path)
		}
		seen[entry.Path] = true
		target := archiveFiles[entry.Path]
		if target == nil || target.UncompressedSize64 > maxBundleBytes {
			return fmt.Errorf("bundle file %q is missing or too large", entry.Path)
		}
		total += int64(target.UncompressedSize64)
		if total > maxBundleBytes {
			return fmt.Errorf("bundle contents exceed %d MiB", maxBundleBytes>>20)
		}
		reader, err := target.Open()
		if err != nil {
			return err
		}
		contents, err := io.ReadAll(io.LimitReader(reader, maxBundleBytes+1))
		_ = reader.Close()
		if err != nil {
			return err
		}
		if int64(len(contents)) != entry.Size {
			return fmt.Errorf("bundle file %q has an invalid size", entry.Path)
		}
		sum := sha256.Sum256(contents)
		if hex.EncodeToString(sum[:]) != entry.SHA256 {
			return fmt.Errorf("bundle file %q failed SHA-256 verification", entry.Path)
		}
	}
	if len(seen)+1 != len(archive.File) || archiveFiles[bundleManifest] == nil {
		return errors.New("bundle contains files not listed in its manifest")
	}
	if !seen[meta.Config] {
		return errors.New("bundle config is not listed in manifest")
	}
	fmt.Fprintf(os.Stdout, "valid tel agent bundle: %d files\n", len(meta.Files))
	return nil
}
