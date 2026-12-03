package memory

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
)

type Embedder interface {
	Name() string
	Embed([]string) ([][]float32, error)
}

type CommandEmbedder struct {
	Command string
	Model   string
}

func (c CommandEmbedder) Name() string { return c.Model }

func (c CommandEmbedder) Embed(texts []string) ([][]float32, error) {
	return c.embedWithType(texts, "")
}

func (c CommandEmbedder) EmbedPassages(texts []string) ([][]float32, error) {
	return c.embedWithType(texts, "passage")
}

func (c CommandEmbedder) EmbedQuery(texts []string) ([][]float32, error) {
	return c.embedWithType(texts, "query")
}

func (c CommandEmbedder) embedWithType(texts []string, inputType string) ([][]float32, error) {
	payload, err := json.Marshal(struct {
		Texts     []string `json:"texts"`
		Model     string   `json:"model"`
		InputType string   `json:"input_type,omitempty"`
	}{Texts: texts, Model: c.Model, InputType: inputType})
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("sh", "-c", c.Command)
	cmd.Stdin = bytes.NewReader(payload)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("embed command: %w: %s", err, truncateUTF8(stderr.String(), 300))
	}
	var out struct {
		Vectors [][]float32 `json:"vectors"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		return nil, fmt.Errorf("embed command output: %w", err)
	}
	if len(out.Vectors) != len(texts) {
		return nil, fmt.Errorf("embed command returned %d vectors for %d texts", len(out.Vectors), len(texts))
	}
	return out.Vectors, nil
}

type passageEmbedder interface {
	EmbedPassages([]string) ([][]float32, error)
}

type queryEmbedder interface {
	EmbedQuery([]string) ([][]float32, error)
}

func embedPassages(embedder Embedder, texts []string) ([][]float32, error) {
	if typed, ok := embedder.(passageEmbedder); ok {
		return typed.EmbedPassages(texts)
	}
	return embedder.Embed(texts)
}

func embedQuery(embedder Embedder, texts []string) ([][]float32, error) {
	if typed, ok := embedder.(queryEmbedder); ok {
		return typed.EmbedQuery(texts)
	}
	return embedder.Embed(texts)
}

func EmbedderFromEnv() Embedder {
	command := os.Getenv("LOVE_EMBED_CMD")
	model := os.Getenv("LOVE_EMBED_MODEL")
	if command == "" || model == "" {
		return nil
	}
	return CommandEmbedder{Command: command, Model: model}
}

func normalizeVector(v []float32) ([]float32, error) {
	if len(v) == 0 {
		return nil, fmt.Errorf("embedding vector is empty")
	}
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 || math.IsNaN(sum) || math.IsInf(sum, 0) {
		return nil, fmt.Errorf("embedding vector has no usable norm")
	}
	norm := math.Sqrt(sum)
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = float32(float64(x) / norm)
	}
	return out, nil
}

func encodeVector(v []float32) []byte {
	out := make([]byte, len(v)*4)
	for i, x := range v {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(x))
	}
	return out
}

func decodeVector(raw []byte) ([]float32, error) {
	if len(raw)%4 != 0 || len(raw) == 0 {
		return nil, fmt.Errorf("stored vector has %d bytes", len(raw))
	}
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return out, nil
}

func ensureEmbeddings(db *sql.DB, embedder Embedder) error {
	model := embedder.Name()
	if model == "" {
		return fmt.Errorf("embedder model name is empty")
	}
	var stored string
	err := db.QueryRow(`select v from meta where k='embed_model'`).Scan(&stored)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if stored != model {
		if _, err := db.Exec(`delete from vec`); err != nil {
			return err
		}
		if _, err := db.Exec(`insert or replace into meta(k,v) values('embed_model',?)`, model); err != nil {
			return err
		}
	}
	for {
		rows, err := db.Query(`select lines.id, lines.text from lines left join vec on vec.id=lines.id where vec.id is null order by lines.id limit 256`)
		if err != nil {
			return err
		}
		var ids []int64
		var texts []string
		for rows.Next() {
			var id int64
			var text string
			if err := rows.Scan(&id, &text); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
			texts = append(texts, text)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		vectors, err := embedPassages(embedder, texts)
		if err != nil {
			return err
		}
		if len(vectors) != len(texts) {
			return fmt.Errorf("embedder returned %d vectors for %d texts", len(vectors), len(texts))
		}
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		for i, vector := range vectors {
			normalized, err := normalizeVector(vector)
			if err != nil {
				tx.Rollback()
				return err
			}
			if _, err := tx.Exec(`insert or replace into vec(id,v) values(?,?)`, ids[i], encodeVector(normalized)); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
}

type vectorScore struct {
	id    int64
	score float64
}

func vectorRank(db *sql.DB, embedder Embedder, query string) ([]int64, error) {
	if err := ensureEmbeddings(db, embedder); err != nil {
		return nil, err
	}
	vectors, err := embedQuery(embedder, []string{query})
	if err != nil {
		return nil, err
	}
	if len(vectors) != 1 {
		return nil, fmt.Errorf("embedder returned %d vectors for one query", len(vectors))
	}
	qv, err := normalizeVector(vectors[0])
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(`select id,v from vec`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var scored []vectorScore
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, err
		}
		v, err := decodeVector(raw)
		if err != nil {
			return nil, err
		}
		if len(v) != len(qv) {
			return nil, fmt.Errorf("stored vector dimension %d does not match query dimension %d", len(v), len(qv))
		}
		var dot float64
		for i := range qv {
			dot += float64(qv[i]) * float64(v[i])
		}
		scored = append(scored, vectorScore{id: id, score: dot})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].id < scored[j].id
	})
	if len(scored) > 30 {
		scored = scored[:30]
	}
	out := make([]int64, 0, len(scored))
	for _, item := range scored {
		out = append(out, item.id)
	}
	return out, nil
}
