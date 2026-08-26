// Package blob stores media artefacts — snapshots, recordings, alarm
// attachments — behind one interface.
//
// The interface is deliberately small. S3 already is an interface; wrapping it
// in a repository pattern would buy nothing and cost the multipart and
// lifecycle features that matter at this volume. What this abstraction does buy
// is a filesystem implementation for the local stack and an in-memory one for
// tests, neither of which needs a container.
package blob

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// ErrNotFound means no object exists at that key.
var ErrNotFound = errors.New("blob: object not found")

// Object describes a stored artefact.
type Object struct {
	Key         string
	Size        int64
	ContentType string
	StoredAt    time.Time
	// Meta carries searchable attributes. It must never hold a credential.
	Meta map[string]string
}

// Store persists artefacts.
type Store interface {
	// Put stores an object, overwriting any existing one at that key.
	Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (Object, error)
	// Get opens an object for reading. The caller closes it.
	Get(ctx context.Context, key string) (io.ReadCloser, Object, error)
	// Stat returns an object's metadata.
	Stat(ctx context.Context, key string) (Object, error)
	// List returns objects under a prefix, in key order.
	List(ctx context.Context, prefix string, limit int) ([]Object, error)
	// Delete removes an object. Deleting an absent key is not an error.
	Delete(ctx context.Context, key string) error
}

// Kind classifies an artefact, and becomes the first path segment.
type Kind string

// Artefact kinds.
const (
	KindSnapshot   Kind = "snapshots"
	KindRecording  Kind = "recordings"
	KindAttachment Kind = "attachments"
)

// Key builds the storage path for an artefact.
//
// The layout is deliberate: kind, then date, then device, then filename.
//
//	snapshots/2026/08/27/861234567890123/1756280000-ch1.jpg
//
// Date before device is what makes a lifecycle rule expressible — "everything
// older than ninety days moves to cold storage" is a prefix scan, not a
// per-device walk across a hundred thousand directories. Device before filename
// keeps one vehicle's evidence together when somebody is investigating an
// incident.
func Key(kind Kind, device jtid.CanonicalID, at time.Time, name string) string {
	return path.Join(
		string(kind),
		at.UTC().Format("2006/01/02"),
		string(device),
		name,
	)
}

// Memory is an in-process store for tests and the local stack.
type Memory struct {
	mu      sync.RWMutex
	objects map[string][]byte
	meta    map[string]Object
	now     func() time.Time
}

// NewMemory returns an empty store.
func NewMemory(now func() time.Time) *Memory {
	if now == nil {
		now = time.Now
	}
	return &Memory{
		objects: make(map[string][]byte),
		meta:    make(map[string]Object),
		now:     now,
	}
}

// Put implements [Store].
func (m *Memory) Put(_ context.Context, key string, r io.Reader, meta map[string]string) (Object, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return Object{}, fmt.Errorf("blob: read object %s: %w", key, err)
	}
	obj := Object{
		Key:      key,
		Size:     int64(len(data)),
		StoredAt: m.now(),
		Meta:     maps.Clone(meta),
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[key] = data
	m.meta[key] = obj
	return obj, nil
}

// Get implements [Store].
func (m *Memory) Get(_ context.Context, key string) (io.ReadCloser, Object, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	data, ok := m.objects[key]
	if !ok {
		return nil, Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return io.NopCloser(strings.NewReader(string(data))), m.meta[key], nil
}

// Stat implements [Store].
func (m *Memory) Stat(_ context.Context, key string) (Object, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	obj, ok := m.meta[key]
	if !ok {
		return Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
	}
	return obj, nil
}

// List implements [Store].
func (m *Memory) List(_ context.Context, prefix string, limit int) ([]Object, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var out []Object
	for key, obj := range m.meta {
		if strings.HasPrefix(key, prefix) {
			out = append(out, obj)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Delete implements [Store].
func (m *Memory) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objects, key)
	delete(m.meta, key)
	return nil
}

// Len reports how many objects are held.
func (m *Memory) Len() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return len(m.objects)
}

// Bytes reports the total stored.
func (m *Memory) Bytes() int64 {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var n int64
	for _, d := range m.objects {
		n += int64(len(d))
	}
	return n
}

// Dir stores artefacts on the filesystem, for the local stack.
type Dir struct {
	root string
	now  func() time.Time
}

// NewDir returns a store rooted at root, creating it if needed.
func NewDir(root string, now func() time.Time) (*Dir, error) {
	if now == nil {
		now = time.Now
	}
	if err := os.MkdirAll(root, 0o750); err != nil {
		return nil, fmt.Errorf("blob: create root %s: %w", root, err)
	}
	return &Dir{root: root, now: now}, nil
}

// resolve maps a key onto a path, refusing anything that would escape the root.
//
// Keys reach this from device-supplied filenames, so traversal is an input the
// store must expect rather than an anomaly.
func (d *Dir) resolve(key string) (string, error) {
	clean := filepath.Clean("/" + filepath.FromSlash(key))
	full := filepath.Join(d.root, clean)
	if !strings.HasPrefix(full, filepath.Clean(d.root)+string(os.PathSeparator)) {
		return "", fmt.Errorf("blob: key %q escapes the store root", key)
	}
	return full, nil
}

// Put implements [Store].
func (d *Dir) Put(_ context.Context, key string, r io.Reader, meta map[string]string) (Object, error) {
	full, err := d.resolve(key)
	if err != nil {
		return Object{}, err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
		return Object{}, fmt.Errorf("blob: create directory for %s: %w", key, err)
	}
	//nolint:gosec // G304: full is resolved and root-confined by resolve above
	f, err := os.OpenFile(full, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return Object{}, fmt.Errorf("blob: create %s: %w", key, err)
	}
	defer func() { _ = f.Close() }()

	n, err := io.Copy(f, r)
	if err != nil {
		return Object{}, fmt.Errorf("blob: write %s: %w", key, err)
	}
	if err := d.writeMeta(full, meta); err != nil {
		return Object{}, err
	}
	return Object{Key: key, Size: n, StoredAt: d.now(), Meta: maps.Clone(meta)}, nil
}

// metaSuffix names the sidecar holding an object's attributes.
//
// S3 carries metadata on the object itself. A filesystem does not, short of
// extended attributes, which are not portable and are silently dropped by
// several copy tools. A sidecar is visible, survives a copy, and is trivially
// inspectable — which for the store that backs local development is worth more
// than elegance.
//
// Losing metadata is not cosmetic: a firmware image whose version and
// manufacturer are gone is an unidentifiable blob that cannot be safely sent
// to anything.
const metaSuffix = ".meta.json"

func (d *Dir) writeMeta(full string, meta map[string]string) error {
	if len(meta) == 0 {
		// Nothing to record. Any sidecar from a previous Put of this key is
		// removed, so an overwrite cannot inherit stale attributes.
		if err := os.Remove(full + metaSuffix); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("blob: clear metadata: %w", err)
		}
		return nil
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return fmt.Errorf("blob: encode metadata: %w", err)
	}
	if err := os.WriteFile(full+metaSuffix, raw, 0o600); err != nil {
		return fmt.Errorf("blob: write metadata: %w", err)
	}
	return nil
}

func (d *Dir) readMeta(full string) map[string]string {
	raw, err := os.ReadFile(full + metaSuffix) //nolint:gosec // G304: root-confined by resolve
	if err != nil {
		return nil
	}
	var meta map[string]string
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil
	}
	return meta
}

// Get implements [Store].
func (d *Dir) Get(ctx context.Context, key string) (io.ReadCloser, Object, error) {
	full, err := d.resolve(key)
	if err != nil {
		return nil, Object{}, err
	}
	f, err := os.Open(full) //nolint:gosec // G304: path is resolved and root-confined above
	if err != nil {
		if os.IsNotExist(err) {
			return nil, Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return nil, Object{}, err
	}
	obj, err := d.Stat(ctx, key)
	if err != nil {
		_ = f.Close()
		return nil, Object{}, err
	}
	return f, obj, nil
}

// Stat implements [Store].
func (d *Dir) Stat(_ context.Context, key string) (Object, error) {
	full, err := d.resolve(key)
	if err != nil {
		return Object{}, err
	}
	fi, err := os.Stat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return Object{}, fmt.Errorf("%w: %s", ErrNotFound, key)
		}
		return Object{}, err
	}
	return Object{Key: key, Size: fi.Size(), StoredAt: fi.ModTime(), Meta: d.readMeta(full)}, nil
}

// List implements [Store].
func (d *Dir) List(_ context.Context, prefix string, limit int) ([]Object, error) {
	var out []Object
	root := filepath.Clean(d.root)

	err := filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			// The path is not under the root, so it is not ours to list.
			// Skipping beats aborting the whole walk for one stray entry.
			return nil //nolint:nilerr // deliberately skipping an unrelated path
		}
		key := filepath.ToSlash(rel)
		// A sidecar is an implementation detail of this store, not an object.
		if strings.HasSuffix(key, metaSuffix) {
			return nil
		}
		if !strings.HasPrefix(key, prefix) {
			return nil
		}
		out = append(out, Object{
			Key: key, Size: fi.Size(), StoredAt: fi.ModTime(), Meta: d.readMeta(p),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// Delete implements [Store].
func (d *Dir) Delete(_ context.Context, key string) error {
	full, err := d.resolve(key)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	// The sidecar goes with it, or the next Put of the same key inherits the
	// deleted object's attributes.
	if err := os.Remove(full + metaSuffix); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
