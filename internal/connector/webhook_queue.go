package connector

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// WebhookIngestRecord is one verified webhook signal held by the durable
// ingress queue. ID identifies the queue record; DedupKey is the deterministic
// Core idempotency key of the signal it carries ((connectionId, sourceEventId)).
type WebhookIngestRecord struct {
	ID         string                    `json:"id"`
	DedupKey   string                    `json:"dedupKey"`
	EnqueuedAt time.Time                 `json:"enqueuedAt"`
	Signal     contract.NormalizedSignal `json:"signal"`
}

// WebhookIngestQueue is the durable handoff between webhook acknowledgement
// and forwarding to Core. Enqueue must make its record durable before it
// returns successfully. Ack removes a record only after Core has accepted the
// signal; implementations must treat a missing record as already acknowledged.
type WebhookIngestQueue interface {
	Enqueue(ctx context.Context, sig contract.NormalizedSignal) (WebhookIngestRecord, error)
	// List returns unacknowledged records, oldest first. A limit <= 0 means no limit.
	List(ctx context.Context, limit int) ([]WebhookIngestRecord, error)
	Ack(ctx context.Context, id string) error
	Close() error
}

// WebhookSignalDedupKey is the exact idempotency identity Core applies to a
// NormalizedSignal. It is length-prefixed so every pair of connection and
// source-event identifiers has one unambiguous key.
func WebhookSignalDedupKey(sig contract.NormalizedSignal) string {
	return strconv.Itoa(len(sig.ConnectionID)) + ":" + sig.ConnectionID + "|" + sig.SourceEventID
}

var errWebhookQueueClosed = errors.New("connector: webhook ingest queue is closed")

const (
	ingestRecordSuffix = ".json"
	ingestTempPrefix   = ".ingest-tmp-"
)

// FileIngestQueue is a WebhookIngestQueue backed by one fsync'd file per
// record in a dedicated local directory. Each enqueue writes a temporary file,
// fsyncs it, atomically renames it into place, and fsyncs the directory before
// returning. Ack removes the record file and fsyncs the directory. Reopening
// the directory recovers every unacknowledged record.
//
// The queue is safe for concurrent goroutines in one process. It does not
// implement cross-process exclusion: exactly one process may own a queue
// directory at a time.
type FileIngestQueue struct {
	dir string

	mu     sync.Mutex
	closed bool
	seq    uint64
}

// OpenFileIngestQueue opens or creates the durable queue rooted at dir and
// recovers the sequence position of every record already present. Incomplete
// temporary writes left by a crash are removed; they were never acknowledged.
func OpenFileIngestQueue(dir string) (*FileIngestQueue, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("connector: a file ingest queue needs a directory")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("connector: create ingest queue directory: %w", err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("connector: stat ingest queue directory: %w", err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("connector: ingest queue path %q is not a directory", dir)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("connector: scan ingest queue directory: %w", err)
	}
	q := &FileIngestQueue{dir: dir}
	removedTemp := false
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ingestTempPrefix) {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("connector: remove incomplete ingest write %q: %w", name, err)
			}
			removedTemp = true
			continue
		}
		id, ok := ingestRecordIDFromFilename(name)
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(id[:20], 10, 64)
		if err == nil && n > q.seq {
			q.seq = n
		}
	}
	if removedTemp {
		if err := syncIngestDir(dir); err != nil {
			return nil, fmt.Errorf("connector: fsync ingest queue cleanup: %w", err)
		}
	}
	return q, nil
}

func ingestRecordIDFromFilename(name string) (string, bool) {
	if !strings.HasSuffix(name, ingestRecordSuffix) {
		return "", false
	}
	id := strings.TrimSuffix(name, ingestRecordSuffix)
	return id, validIngestRecordID(id)
}

func validIngestRecordID(id string) bool {
	if len(id) != 37 || id[20] != '-' {
		return false
	}
	for i := 0; i < 20; i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	for i := 21; i < 37; i++ {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (q *FileIngestQueue) checkOpen() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return errWebhookQueueClosed
	}
	return nil
}

// Enqueue validates and durably persists sig. If the context is cancelled
// after the record has been fsync'd, Enqueue returns both the record and the
// context error; the record may therefore exist even though an error is
// returned. This is deliberate at-least-once behavior.
func (q *FileIngestQueue) Enqueue(ctx context.Context, sig contract.NormalizedSignal) (WebhookIngestRecord, error) {
	if err := validateWebhookSignal(sig); err != nil {
		return WebhookIngestRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return WebhookIngestRecord{}, err
	}

	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return WebhookIngestRecord{}, fmt.Errorf("connector: generate ingest record id: %w", err)
	}
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return WebhookIngestRecord{}, errWebhookQueueClosed
	}
	q.seq++
	seq := q.seq
	q.mu.Unlock()

	rec := WebhookIngestRecord{
		ID:         fmt.Sprintf("%020d-%s", seq, hex.EncodeToString(random[:])),
		DedupKey:   WebhookSignalDedupKey(sig),
		EnqueuedAt: time.Now().UTC(),
		Signal:     sig,
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return WebhookIngestRecord{}, fmt.Errorf("connector: encode ingest record: %w", err)
	}
	if err := writeIngestFileDurably(q.dir, rec.ID+ingestRecordSuffix, raw); err != nil {
		return WebhookIngestRecord{}, err
	}
	if err := ctx.Err(); err != nil {
		return rec, err
	}
	return rec, nil
}

// List returns a consistent oldest-first snapshot of the record files that
// still exist. A record acknowledged concurrently while List runs is simply
// absent from the snapshot.
func (q *FileIngestQueue) List(ctx context.Context, limit int) ([]WebhookIngestRecord, error) {
	if err := q.checkOpen(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(q.dir) // os.ReadDir returns names sorted lexically.
	if err != nil {
		return nil, fmt.Errorf("connector: scan ingest queue: %w", err)
	}
	var out []WebhookIngestRecord
	for _, entry := range entries {
		if limit > 0 && len(out) >= limit {
			break
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if entry.IsDir() {
			continue
		}
		id, ok := ingestRecordIDFromFilename(entry.Name())
		if !ok {
			continue
		}
		path := filepath.Join(q.dir, entry.Name())
		raw, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue // acknowledged while the snapshot was being read
		}
		if err != nil {
			return nil, fmt.Errorf("connector: read ingest record %q: %w", id, err)
		}
		var rec WebhookIngestRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return nil, fmt.Errorf("connector: decode ingest record %q: %w", id, err)
		}
		if rec.ID != id {
			return nil, fmt.Errorf("connector: ingest record file %q contains id %q", id, rec.ID)
		}
		if err := validateWebhookSignal(rec.Signal); err != nil {
			return nil, fmt.Errorf("connector: ingest record %q is invalid: %w", id, err)
		}
		if rec.DedupKey != WebhookSignalDedupKey(rec.Signal) {
			return nil, fmt.Errorf("connector: ingest record %q has mismatched dedupKey", id)
		}
		out = append(out, rec)
	}
	return out, nil
}

// Ack removes id durably. A missing id is already acknowledged and is not an
// error; an id not shaped like a queue id is rejected so a path can never be
// smuggled into the queue directory.
func (q *FileIngestQueue) Ack(ctx context.Context, id string) error {
	if err := q.checkOpen(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validIngestRecordID(id) {
		return fmt.Errorf("connector: invalid ingest record id %q", id)
	}
	path := filepath.Join(q.dir, id+ingestRecordSuffix)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("connector: remove acknowledged ingest record %q: %w", id, err)
	}
	if err := syncIngestDir(q.dir); err != nil {
		return fmt.Errorf("connector: fsync acknowledged ingest record %q: %w", id, err)
	}
	return nil
}

// Close prevents new operations. It does not remove or alter queued records;
// the queue has no open resources beyond the files it writes per operation.
func (q *FileIngestQueue) Close() error {
	q.mu.Lock()
	q.closed = true
	q.mu.Unlock()
	return nil
}

func writeIngestFileDurably(dir, finalName string, raw []byte) error {
	tmp, err := os.CreateTemp(dir, ingestTempPrefix+"*")
	if err != nil {
		return fmt.Errorf("connector: create temporary ingest record: %w", err)
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // after a successful rename this path no longer exists

	for len(raw) > 0 {
		n, err := tmp.Write(raw)
		if err != nil {
			_ = tmp.Close()
			return fmt.Errorf("connector: write ingest record: %w", err)
		}
		if n == 0 {
			_ = tmp.Close()
			return fmt.Errorf("connector: write ingest record: %w", io.ErrShortWrite)
		}
		raw = raw[n:]
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("connector: fsync ingest record contents: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("connector: close ingest record: %w", err)
	}
	if err := os.Rename(tmpName, filepath.Join(dir, finalName)); err != nil {
		return fmt.Errorf("connector: commit ingest record: %w", err)
	}
	if err := syncIngestDir(dir); err != nil {
		return fmt.Errorf("connector: fsync ingest queue directory: %w", err)
	}
	return nil
}

func syncIngestDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
