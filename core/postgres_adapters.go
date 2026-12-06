package tel

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// PostgresProjectConversationStore persists project-room messages in PostgreSQL.
type PostgresProjectConversationStore struct {
	DB     *sql.DB
	RoomID string
}

func NewPostgresProjectConversationStore(db *sql.DB, roomID ...string) (*PostgresProjectConversationStore, error) {
	if db == nil {
		return nil, errors.New("postgres database is required")
	}
	room := "default"
	if len(roomID) > 0 {
		room = strings.TrimSpace(roomID[0])
	}
	if room == "" {
		return nil, errors.New("project room ID is required")
	}
	return &PostgresProjectConversationStore{DB: db, RoomID: room}, nil
}

func (s *PostgresProjectConversationStore) EnsureSchema(ctx context.Context) error {
	if s == nil || s.DB == nil || strings.TrimSpace(s.RoomID) == "" {
		return errors.New("postgres database and project room ID are required")
	}
	_, err := s.DB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS tel_project_messages (
		id bigserial PRIMARY KEY,
		room_id text NOT NULL DEFAULT 'default',
		sender text NOT NULL,
		recipient text,
		content text NOT NULL CHECK (octet_length(content) <= 65536),
		created_at timestamptz NOT NULL DEFAULT now()
	)`)
	if err != nil {
		return fmt.Errorf("create project conversation table: %w", err)
	}
	if _, err := s.DB.ExecContext(ctx, `ALTER TABLE tel_project_messages ADD COLUMN IF NOT EXISTS room_id text NOT NULL DEFAULT 'default'`); err != nil {
		return fmt.Errorf("add project room ID column: %w", err)
	}
	_, err = s.DB.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS tel_project_messages_room_recipient_id_idx ON tel_project_messages(room_id, recipient, id)`)
	if err != nil {
		return fmt.Errorf("index project conversation table: %w", err)
	}
	return nil
}

func (s *PostgresProjectConversationStore) Send(ctx context.Context, sender, recipient, content string) (ProjectMessage, error) {
	if s == nil || s.DB == nil || strings.TrimSpace(s.RoomID) == "" {
		return ProjectMessage{}, errors.New("postgres database and project room ID are required")
	}
	if sender == "" || strings.TrimSpace(content) == "" || len(content) > 64<<10 {
		return ProjectMessage{}, errors.New("project message requires a sender and content up to 64 KiB")
	}
	var message ProjectMessage
	var recipientValue sql.NullString
	err := s.DB.QueryRowContext(ctx, `WITH room_lock AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended($1, 0)))
		INSERT INTO tel_project_messages(room_id, sender, recipient, content)
		SELECT $1, $2, NULLIF($3, ''), $4 FROM room_lock
		RETURNING id, sender, recipient, content, created_at`, s.RoomID, sender, recipient, content).
		Scan(&message.ID, &message.Sender, &recipientValue, &message.Content, &message.CreatedAt)
	if err != nil {
		return ProjectMessage{}, fmt.Errorf("insert project message: %w", err)
	}
	message.Recipient = recipientValue.String
	return message, nil
}

func (s *PostgresProjectConversationStore) Read(ctx context.Context, reader string, afterID uint64, limit uint32) ([]ProjectMessage, error) {
	if s == nil || s.DB == nil || strings.TrimSpace(s.RoomID) == "" {
		return nil, errors.New("postgres database and project room ID are required")
	}
	if reader == "" {
		return nil, errors.New("reader agent ID is required")
	}
	if limit == 0 {
		limit = 50
	}
	if limit > maxProjectConversationRead {
		return nil, fmt.Errorf("message limit cannot exceed %d", maxProjectConversationRead)
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id, sender, recipient, content, created_at
		FROM tel_project_messages
		WHERE room_id = $1 AND id > $2 AND (recipient IS NULL OR recipient = $3 OR sender = $3)
		ORDER BY id LIMIT $4`, s.RoomID, afterID, reader, limit)
	if err != nil {
		return nil, fmt.Errorf("read project messages: %w", err)
	}
	defer rows.Close()
	messages := make([]ProjectMessage, 0, limit)
	for rows.Next() {
		var message ProjectMessage
		var recipient sql.NullString
		if err := rows.Scan(&message.ID, &message.Sender, &recipient, &message.Content, &message.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan project message: %w", err)
		}
		message.Recipient = recipient.String
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate project messages: %w", err)
	}
	return messages, nil
}

// PostgresVectorStore stores fixed-dimension vectors in pgvector. Table must be
// an unqualified SQL identifier; schema creation also enables the vector extension.
type PostgresVectorStore struct {
	DB        *sql.DB
	Table     string
	Dimension int
}

var postgresIdentifier = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

func NewPostgresVectorStore(db *sql.DB, table string, dimension int) (*PostgresVectorStore, error) {
	if db == nil {
		return nil, errors.New("postgres database is required")
	}
	if !postgresIdentifier.MatchString(table) {
		return nil, errors.New("vector table must be a simple SQL identifier of at most 63 characters")
	}
	if dimension < 1 || dimension > 16000 {
		return nil, errors.New("vector dimension must be between 1 and 16000")
	}
	return &PostgresVectorStore{DB: db, Table: table, Dimension: dimension}, nil
}

func (s *PostgresVectorStore) EnsureSchema(ctx context.Context) error {
	if err := s.validate(); err != nil {
		return err
	}
	if _, err := s.DB.ExecContext(ctx, `CREATE EXTENSION IF NOT EXISTS vector`); err != nil {
		return fmt.Errorf("enable pgvector extension: %w", err)
	}
	table := `"` + s.Table + `"`
	query := fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		id text PRIMARY KEY,
		text_content text NOT NULL,
		embedding vector(%d) NOT NULL,
		metadata jsonb NOT NULL DEFAULT '{}'::jsonb
	)`, table, s.Dimension)
	if _, err := s.DB.ExecContext(ctx, query); err != nil {
		return fmt.Errorf("create pgvector table: %w", err)
	}
	indexName := s.hnswIndexName()
	var indexQuery string
	switch {
	case s.Dimension <= 2000:
		indexQuery = fmt.Sprintf(`CREATE INDEX IF NOT EXISTS "%s" ON %s USING hnsw (embedding vector_cosine_ops)`, indexName, table)
	case s.Dimension <= 4000:
		indexQuery = fmt.Sprintf(`CREATE INDEX IF NOT EXISTS "%s" ON %s USING hnsw ((embedding::halfvec(%d)) halfvec_cosine_ops)`, indexName, table, s.Dimension)
	default:
		indexQuery = fmt.Sprintf(`CREATE INDEX IF NOT EXISTS "%s" ON %s USING hnsw ((binary_quantize(embedding)::bit(%d)) bit_hamming_ops)`, indexName, table, s.Dimension)
	}
	if _, err := s.DB.ExecContext(ctx, indexQuery); err != nil {
		return fmt.Errorf("create pgvector HNSW index: %w", err)
	}
	return nil
}

func (s *PostgresVectorStore) hnswIndexName() string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", s.Table, s.Dimension)))
	return fmt.Sprintf("tel_hnsw_%x", sum[:8])
}

func (s *PostgresVectorStore) Upsert(ctx context.Context, records []VectorRecord) error {
	if err := s.validate(); err != nil {
		return err
	}
	if len(records) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(records))
	for _, record := range records {
		if err := validateVectorRecord(record, s.Dimension); err != nil {
			return err
		}
		if _, ok := seen[record.ID]; ok {
			return fmt.Errorf("duplicate vector record id %q in upsert", record.ID)
		}
		seen[record.ID] = struct{}{}
	}
	table := `"` + s.Table + `"`
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin pgvector upsert: %w", err)
	}
	defer tx.Rollback()
	for _, record := range records {
		if record.Metadata == nil {
			record.Metadata = map[string]any{}
		}
		metadata, err := json.Marshal(record.Metadata)
		if err != nil {
			return fmt.Errorf("encode vector metadata %q: %w", record.ID, err)
		}
		query := fmt.Sprintf(`INSERT INTO %s(id, text_content, embedding, metadata) VALUES ($1, $2, $3::vector, $4::jsonb)
			ON CONFLICT(id) DO UPDATE SET text_content=EXCLUDED.text_content, embedding=EXCLUDED.embedding, metadata=EXCLUDED.metadata`, table)
		if _, err := tx.ExecContext(ctx, query, record.ID, record.Text, pgvectorLiteral(record.Vector), string(metadata)); err != nil {
			return fmt.Errorf("upsert vector record %q: %w", record.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit pgvector upsert: %w", err)
	}
	return nil
}

func (s *PostgresVectorStore) Delete(ctx context.Context, ids []string) error {
	if err := s.validate(); err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	table := `"` + s.Table + `"`
	for _, id := range ids {
		query := fmt.Sprintf(`DELETE FROM %s WHERE id = $1`, table)
		if _, err := s.DB.ExecContext(ctx, query, id); err != nil {
			return fmt.Errorf("delete vector record %q: %w", id, err)
		}
	}
	return nil
}

func (s *PostgresVectorStore) SearchVector(ctx context.Context, vector []float64, topK uint32) ([]VectorMatch, error) {
	return s.SearchVectorFiltered(ctx, vector, topK, nil)
}

func (s *PostgresVectorStore) SearchVectorFiltered(ctx context.Context, vector []float64, topK uint32, filter VectorMetadataFilter) ([]VectorMatch, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	if topK == 0 || topK > maxVectorSearchResults {
		return nil, fmt.Errorf("topK must be between 1 and %d", maxVectorSearchResults)
	}
	if len(vector) != s.Dimension {
		return nil, fmt.Errorf("query vector dimension %d does not match index dimension %d", len(vector), s.Dimension)
	}
	if _, err := vectorNorm(vector); err != nil {
		return nil, fmt.Errorf("invalid query vector: %w", err)
	}
	if filter == nil {
		filter = VectorMetadataFilter{}
	}
	metadata, err := json.Marshal(filter)
	if err != nil {
		return nil, fmt.Errorf("encode vector metadata filter: %w", err)
	}
	table := `"` + s.Table + `"`
	var query string
	var args []any
	if s.Dimension <= 2000 {
		query = fmt.Sprintf(`SELECT id, text_content, metadata, 1 - (embedding <=> $1::vector) AS score FROM %s
			WHERE metadata @> $2::jsonb ORDER BY embedding <=> $1::vector LIMIT $3`, table)
		args = []any{pgvectorLiteral(vector), string(metadata), topK}
	} else if s.Dimension <= 4000 {
		query = fmt.Sprintf(`SELECT id, text_content, metadata, 1 - (embedding <=> $1::vector) AS score FROM %s
			WHERE metadata @> $2::jsonb ORDER BY embedding::halfvec(%d) <=> $1::halfvec(%d) LIMIT $3`, table, s.Dimension, s.Dimension)
		args = []any{pgvectorLiteral(vector), string(metadata), topK}
	} else {
		candidates := min(int(topK)*10, 1000)
		query = fmt.Sprintf(`SELECT id, text_content, metadata, 1 - (embedding <=> $1::vector) AS score FROM (
			SELECT id, text_content, metadata, embedding FROM %s WHERE metadata @> $2::jsonb
			ORDER BY binary_quantize(embedding)::bit(%d) <~> binary_quantize($1::vector)::bit(%d) LIMIT $3
		) AS candidates ORDER BY embedding <=> $1::vector LIMIT $4`, table, s.Dimension, s.Dimension)
		args = []any{pgvectorLiteral(vector), string(metadata), candidates, topK}
	}
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("search pgvector records: %w", err)
	}
	defer rows.Close()
	matches := make([]VectorMatch, 0, topK)
	for rows.Next() {
		var document Document
		var metadataJSON []byte
		var score float64
		if err := rows.Scan(&document.ID, &document.Text, &metadataJSON, &score); err != nil {
			return nil, fmt.Errorf("scan pgvector match: %w", err)
		}
		if len(metadataJSON) > 0 {
			if err := json.Unmarshal(metadataJSON, &document.Metadata); err != nil {
				return nil, fmt.Errorf("decode metadata for vector %q: %w", document.ID, err)
			}
		}
		matches = append(matches, VectorMatch{Document: document, Score: score})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pgvector results: %w", err)
	}
	return matches, nil
}

func (s *PostgresVectorStore) validate() error {
	if s == nil || s.DB == nil {
		return errors.New("postgres database is required")
	}
	if !postgresIdentifier.MatchString(s.Table) {
		return errors.New("vector table must be a simple SQL identifier of at most 63 characters")
	}
	if s.Dimension < 1 || s.Dimension > 16000 {
		return errors.New("vector dimension must be between 1 and 16000")
	}
	return nil
}

func pgvectorLiteral(vector []float64) string {
	var b strings.Builder
	b.WriteByte('[')
	for index, value := range vector {
		if index > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(value, 'g', -1, 64))
	}
	b.WriteByte(']')
	return b.String()
}

var _ ProjectConversationStore = (*PostgresProjectConversationStore)(nil)
var _ VectorSearchStore = (*PostgresVectorStore)(nil)
