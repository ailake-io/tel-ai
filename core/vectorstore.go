package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
)

const maxVectorSearchResults = 100

// VectorRecord is a document and its caller-supplied embedding.
type VectorRecord struct {
	ID       string         `json:"id"`
	Text     string         `json:"text"`
	Vector   []float64      `json:"vector"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// VectorMatch includes cosine similarity for a matching stored record.
type VectorMatch struct {
	Document Document `json:"document"`
	Score    float64  `json:"score"`
}

// VectorMetadataFilter matches exact scalar values in record metadata. Every
// supplied key must match (logical AND); an empty filter matches all records.
type VectorMetadataFilter map[string]any

// VectorSearchStore is the storage contract used by VectorStoreRetriever.
type VectorSearchStore interface {
	Upsert(context.Context, []VectorRecord) error
	Delete(context.Context, []string) error
	SearchVector(context.Context, []float64, uint32) ([]VectorMatch, error)
}

// Embedder maps query text to the same vector space used when upserting records.
type Embedder interface {
	Embed(context.Context, string) ([]float64, error)
}

// VectorStoreRetriever adapts an embedder and vector store to Retriever.
type VectorStoreRetriever struct {
	Store          VectorSearchStore
	Embedder       Embedder
	MetadataFilter VectorMetadataFilter
}

func (r VectorStoreRetriever) Search(ctx context.Context, query string, limit uint32) ([]Document, error) {
	if r.Store == nil || r.Embedder == nil {
		return nil, errors.New("vector store and embedder are required")
	}
	vector, err := r.Embedder.Embed(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("embed retrieval query: %w", err)
	}
	var matches []VectorMatch
	if filtered, ok := r.Store.(interface {
		SearchVectorFiltered(context.Context, []float64, uint32, VectorMetadataFilter) ([]VectorMatch, error)
	}); ok {
		matches, err = filtered.SearchVectorFiltered(ctx, vector, limit, r.MetadataFilter)
	} else {
		if len(r.MetadataFilter) > 0 {
			return nil, errors.New("configured vector store does not support metadata filters")
		}
		matches, err = r.Store.SearchVector(ctx, vector, limit)
	}
	if err != nil {
		return nil, err
	}
	documents := make([]Document, len(matches))
	for index, match := range matches {
		documents[index] = match.Document
	}
	return documents, nil
}

// FileVectorStore is a single-process embedded vector store with exact cosine
// search. Embeddings are supplied by the application and persisted locally.
type FileVectorStore struct {
	mu        sync.RWMutex
	path      string
	dimension int
	records   map[string]VectorRecord
}

type fileVectorIndex struct {
	Version   int            `json:"version"`
	Dimension int            `json:"dimension"`
	Records   []VectorRecord `json:"records"`
}

// NewFileVectorStore opens or creates a private JSON vector index at path.
func NewFileVectorStore(path string) (*FileVectorStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("vector store path is required")
	}
	store := &FileVectorStore{path: path, records: make(map[string]VectorRecord)}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read vector index: %w", err)
	}
	var index fileVectorIndex
	if err := json.Unmarshal(data, &index); err != nil {
		return nil, fmt.Errorf("decode vector index: %w", err)
	}
	if index.Version != 1 {
		return nil, fmt.Errorf("unsupported vector index version %d", index.Version)
	}
	if index.Dimension < 0 || index.Dimension == 0 && len(index.Records) > 0 {
		return nil, errors.New("vector index has an invalid dimension")
	}
	store.dimension = index.Dimension
	for _, record := range index.Records {
		if err := validateVectorRecord(record, index.Dimension); err != nil {
			return nil, fmt.Errorf("invalid vector record %q: %w", record.ID, err)
		}
		if _, exists := store.records[record.ID]; exists {
			return nil, fmt.Errorf("duplicate vector record id %q", record.ID)
		}
		store.records[record.ID] = cloneVectorRecord(record)
	}
	return store, nil
}

// Upsert adds or replaces records. The first record fixes the index dimension.
func (s *FileVectorStore) Upsert(ctx context.Context, records []VectorRecord) error {
	if len(records) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dimension := s.dimension
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if dimension == 0 {
			dimension = len(record.Vector)
		}
		if err := validateVectorRecord(record, dimension); err != nil {
			return err
		}
		if _, exists := seen[record.ID]; exists {
			return fmt.Errorf("duplicate vector record id %q in upsert", record.ID)
		}
		seen[record.ID] = struct{}{}
	}
	updated := cloneVectorRecords(s.records)
	for _, record := range records {
		updated[record.ID] = cloneVectorRecord(record)
	}
	if err := s.writeIndex(dimension, updated); err != nil {
		return err
	}
	s.records, s.dimension = updated, dimension
	return nil
}

// Delete removes records by ID. Deleting unknown IDs is a no-op.
func (s *FileVectorStore) Delete(ctx context.Context, ids []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.dimension == 0 && len(s.records) == 0 {
		return nil
	}
	updated := cloneVectorRecords(s.records)
	for _, id := range ids {
		delete(updated, id)
	}
	if err := s.writeIndex(s.dimension, updated); err != nil {
		return err
	}
	s.records = updated
	return nil
}

// SearchVector returns the nearest records by cosine similarity, highest first.
func (s *FileVectorStore) SearchVector(ctx context.Context, vector []float64, topK uint32) ([]VectorMatch, error) {
	return s.SearchVectorFiltered(ctx, vector, topK, nil)
}

// SearchVectorFiltered returns cosine-ranked records matching exact metadata
// values. Filter keys are combined with logical AND.
func (s *FileVectorStore) SearchVectorFiltered(ctx context.Context, vector []float64, topK uint32, filter VectorMetadataFilter) ([]VectorMatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if topK == 0 || topK > maxVectorSearchResults {
		return nil, fmt.Errorf("topK must be between 1 and %d", maxVectorSearchResults)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.dimension == 0 || len(vector) != s.dimension {
		return nil, fmt.Errorf("query vector dimension %d does not match index dimension %d", len(vector), s.dimension)
	}
	queryNorm, err := vectorNorm(vector)
	if err != nil {
		return nil, fmt.Errorf("invalid query vector: %w", err)
	}
	matches := make([]VectorMatch, 0, len(s.records))
	for _, record := range s.records {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !matchesVectorMetadata(record.Metadata, filter) {
			continue
		}
		candidateNorm, err := vectorNorm(record.Vector)
		if err != nil {
			return nil, fmt.Errorf("invalid stored vector %q: %w", record.ID, err)
		}
		dot := 0.0
		for index, value := range record.Vector {
			dot += (vector[index] / queryNorm) * (value / candidateNorm)
		}
		matches = append(matches, VectorMatch{
			Document: Document{ID: record.ID, Text: record.Text, Metadata: cloneMetadata(record.Metadata)},
			Score:    dot,
		})
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Score == matches[j].Score {
			return matches[i].Document.ID < matches[j].Document.ID
		}
		return matches[i].Score > matches[j].Score
	})
	if len(matches) > int(topK) {
		matches = matches[:topK]
	}
	return matches, nil
}

func matchesVectorMetadata(metadata map[string]any, filter VectorMetadataFilter) bool {
	for key, expected := range filter {
		actual, ok := metadata[key]
		if !ok || !vectorMetadataEqual(actual, expected) {
			return false
		}
	}
	return true
}

func vectorMetadataEqual(actual, expected any) bool {
	if reflect.DeepEqual(actual, expected) {
		return true
	}
	actualNumber, actualOK := metadataNumber(actual)
	expectedNumber, expectedOK := metadataNumber(expected)
	return actualOK && expectedOK && actualNumber == expectedNumber
}

func metadataNumber(value any) (float64, bool) {
	if value == nil {
		return 0, false
	}
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(reflected.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(reflected.Uint()), true
	case reflect.Float32, reflect.Float64:
		return reflected.Float(), true
	default:
		return 0, false
	}
}

func (s *FileVectorStore) writeIndex(dimension int, records map[string]VectorRecord) error {
	ordered := make([]VectorRecord, 0, len(records))
	for _, record := range records {
		ordered = append(ordered, record)
	}
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	data, err := json.Marshal(fileVectorIndex{Version: 1, Dimension: dimension, Records: ordered})
	if err != nil {
		return fmt.Errorf("encode vector index: %w", err)
	}
	directory := filepath.Dir(s.path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create vector index directory: %w", err)
	}
	temporary, err := os.CreateTemp(directory, ".tel-vectors-*")
	if err != nil {
		return fmt.Errorf("create temporary vector index: %w", err)
	}
	defer os.Remove(temporary.Name())
	if err := temporary.Chmod(0o600); err != nil {
		temporary.Close()
		return err
	}
	if _, err := temporary.Write(data); err != nil {
		temporary.Close()
		return fmt.Errorf("write vector index: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return fmt.Errorf("sync vector index: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close vector index: %w", err)
	}
	if err := os.Rename(temporary.Name(), s.path); err != nil {
		return fmt.Errorf("replace vector index: %w", err)
	}
	return nil
}

func validateVectorRecord(record VectorRecord, dimension int) error {
	if strings.TrimSpace(record.ID) == "" || strings.TrimSpace(record.Text) == "" {
		return errors.New("id and text are required")
	}
	if len(record.Vector) == 0 || len(record.Vector) != dimension {
		return fmt.Errorf("vector dimension %d does not match required dimension %d", len(record.Vector), dimension)
	}
	if _, err := vectorNorm(record.Vector); err != nil {
		return err
	}
	return nil
}

func vectorNorm(vector []float64) (float64, error) {
	var norm float64
	for _, value := range vector {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return 0, errors.New("vector values must be finite")
		}
		norm = math.Hypot(norm, value)
	}
	if norm == 0 {
		return 0, errors.New("vector norm must be greater than zero")
	}
	return norm, nil
}

func cloneVectorRecord(record VectorRecord) VectorRecord {
	record.Vector = append([]float64(nil), record.Vector...)
	record.Metadata = cloneMetadata(record.Metadata)
	return record
}

func cloneVectorRecords(records map[string]VectorRecord) map[string]VectorRecord {
	result := make(map[string]VectorRecord, len(records))
	for id, record := range records {
		result[id] = cloneVectorRecord(record)
	}
	return result
}

func cloneMetadata(metadata map[string]any) map[string]any {
	if metadata == nil {
		return nil
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return metadata
	}
	var cloned map[string]any
	if json.Unmarshal(encoded, &cloned) != nil {
		return metadata
	}
	return cloned
}
