package tel

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFileVectorStorePersistsAndSearchesCosineSimilarity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vectors", "index.json")
	store, err := NewFileVectorStore(path)
	if err != nil {
		t.Fatal(err)
	}
	records := []VectorRecord{
		{ID: "b", Text: "other direction", Vector: []float64{0, 1}},
		{ID: "a", Text: "closest", Vector: []float64{0.9, 0.1}, Metadata: map[string]any{"category": "guide"}},
		{ID: "c", Text: "same direction", Vector: []float64{1, 0}},
	}
	if err := store.Upsert(context.Background(), records); err != nil {
		t.Fatal(err)
	}
	if mode, err := filepathMode(path); err != nil || mode&0o077 != 0 {
		t.Fatalf("vector index permissions = %04o, err=%v", mode, err)
	}
	reloaded, err := NewFileVectorStore(path)
	if err != nil {
		t.Fatal(err)
	}
	matches, err := reloaded.SearchVector(context.Background(), []float64{1, 0}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 2 || matches[0].Document.ID != "c" || matches[1].Document.ID != "a" {
		t.Fatalf("matches = %+v", matches)
	}
	if matches[1].Document.Metadata["category"] != "guide" || matches[1].Score <= 0.9 {
		t.Fatalf("nearest result metadata/score = %+v", matches[1])
	}
	if err := reloaded.Delete(context.Background(), []string{"c"}); err != nil {
		t.Fatal(err)
	}
	matches, err = reloaded.SearchVector(context.Background(), []float64{1, 0}, 1)
	if err != nil || matches[0].Document.ID != "a" {
		t.Fatalf("after delete matches=%+v err=%v", matches, err)
	}
}

func TestFileVectorStoreFiltersMetadataBeforeRanking(t *testing.T) {
	store, err := NewFileVectorStore(filepath.Join(t.TempDir(), "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(context.Background(), []VectorRecord{
		{ID: "other", Text: "other tenant", Vector: []float64{1, 0}, Metadata: map[string]any{"tenant": "other"}},
		{ID: "target", Text: "target tenant", Vector: []float64{0.8, 0.2}, Metadata: map[string]any{"tenant": "target", "active": true}},
	}); err != nil {
		t.Fatal(err)
	}
	matches, err := store.SearchVectorFiltered(context.Background(), []float64{1, 0}, 5, VectorMetadataFilter{"tenant": "target", "active": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 || matches[0].Document.ID != "target" {
		t.Fatalf("filtered matches = %+v", matches)
	}
}

func TestFileVectorStoreValidatesVectorsAndDimensions(t *testing.T) {
	store, err := NewFileVectorStore(filepath.Join(t.TempDir(), "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	invalid := []VectorRecord{
		{ID: "zero", Text: "zero", Vector: []float64{0, 0}},
		{ID: "nan", Text: "nan", Vector: []float64{math.NaN()}},
		{ID: "bad", Text: "bad", Vector: []float64{1}, Metadata: map[string]any{"invalid": make(chan int)}},
	}
	for _, record := range invalid {
		if err := store.Upsert(context.Background(), []VectorRecord{record}); err == nil {
			t.Errorf("Upsert(%q) unexpectedly succeeded", record.ID)
		}
	}
	if err := store.Upsert(context.Background(), []VectorRecord{{ID: "one", Text: "one", Vector: []float64{1, 0}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(context.Background(), []VectorRecord{{ID: "two", Text: "two", Vector: []float64{1}}}); err == nil {
		t.Fatal("expected mismatched dimension to fail")
	}
	if _, err := store.SearchVector(context.Background(), []float64{1}, 1); err == nil {
		t.Fatal("expected query dimension mismatch to fail")
	}
	if _, err := store.SearchVector(context.Background(), []float64{0, 0}, 1); err == nil {
		t.Fatal("expected zero query to fail")
	}
}

func TestFileVectorStoreMatchesSharedIndexFormat(t *testing.T) {
	store, err := NewFileVectorStore(filepath.Join(t.TempDir(), "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(context.Background(), []VectorRecord{{ID: "shared", Text: "Shared", Vector: []float64{0.1, 0.2}, Metadata: map[string]any{"source": "test"}}}); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileVectorStore(store.path)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := reopened.SearchVector(context.Background(), []float64{0.1, 0.2}, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []VectorMatch{{Document: Document{ID: "shared", Text: "Shared", Metadata: map[string]any{"source": "test"}}, Score: 1}}
	if len(actual) != 1 || actual[0].Document.ID != want[0].Document.ID || actual[0].Document.Text != want[0].Document.Text {
		t.Fatalf("actual=%+v", actual)
	}
	if !reflect.DeepEqual(actual[0].Document.Metadata, map[string]any{"source": "test"}) {
		t.Fatalf("metadata=%v", actual[0].Document.Metadata)
	}
}

func TestFileVectorStoreCanDeleteFromEmptyIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vectors.json")
	store, err := NewFileVectorStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Upsert(context.Background(), []VectorRecord{{ID: "one", Text: "one", Vector: []float64{1, 0}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(context.Background(), []string{"one"}); err != nil {
		t.Fatal(err)
	}
	reopened, err := NewFileVectorStore(path)
	if err != nil {
		t.Fatalf("reopen empty vector index: %v", err)
	}
	matches, err := reopened.SearchVector(context.Background(), []float64{1, 0}, 1)
	if err != nil || len(matches) != 0 {
		t.Fatalf("search empty vector index: matches=%v err=%v", matches, err)
	}
}

func filepathMode(path string) (uint32, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return uint32(info.Mode().Perm()), nil
}
