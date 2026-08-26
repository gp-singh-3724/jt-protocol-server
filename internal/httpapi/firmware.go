package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strings"

	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
	"github.com/gurpreetsingh/jt-protocol-server/pkg/jt808"
)

// FirmwareStore holds upgrade packages.
//
// A consumer-declared subset of the blob store: this surface writes, reads and
// lists, and has no business deleting a firmware image that a device somewhere
// may still be part-way through installing.
//
// It does not use blob.Key's per-device convention. An upgrade package belongs
// to a manufacturer and a version, not to a vehicle, and is keyed by its own
// digest.
type FirmwareStore interface {
	Put(ctx context.Context, key string, r io.Reader, meta map[string]string) (blob.Object, error)
	Get(ctx context.Context, key string) (io.ReadCloser, blob.Object, error)
	List(ctx context.Context, prefix string, limit int) ([]blob.Object, error)
}

// maxFirmwareBytes caps an upload.
//
// Sixteen megabytes is generous for a dashcam image and small enough that a
// mistake cannot fill the bucket. The real constraint is downstream: this
// travels to the device in sub-packages over 4G, so a large image is measured
// in tens of minutes per device and thousands of hours across a fleet.
const maxFirmwareBytes = 16 << 20

// firmwarePrefix namespaces packages inside whatever bucket backs the store.
const firmwarePrefix = "firmware/"

// handleUploadFirmware stores an upgrade package.
//
//	POST /api/v1/firmware?version=2.4.0&manufacturer=IKIO
//
// The body is the image itself. Multipart would be friendlier from a browser
// and would also mean buffering the whole thing to parse it; a raw body streams.
func (s *Server) handleUploadFirmware(w http.ResponseWriter, r *http.Request) {
	if s.opts.Firmware == nil {
		writeError(w, http.StatusServiceUnavailable, "no firmware store configured")
		return
	}

	version := strings.TrimSpace(r.URL.Query().Get("version"))
	if version == "" {
		writeError(w, http.StatusBadRequest, "version is required")
		return
	}
	manufacturer := strings.TrimSpace(r.URL.Query().Get("manufacturer"))
	if manufacturer == "" {
		writeError(w, http.StatusBadRequest, "manufacturer is required: a terminal refuses a package that is not its own")
		return
	}

	// Read into memory rather than streaming to the store, because the digest
	// has to be known before the key is, and because a package that does not
	// fit in memory here would not fit in a message body either.
	body := http.MaxBytesReader(w, r.Body, maxFirmwareBytes)
	image, err := io.ReadAll(body)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge,
			fmt.Sprintf("firmware image exceeds %d bytes", maxFirmwareBytes))
		return
	}
	if len(image) == 0 {
		writeError(w, http.StatusBadRequest, "firmware image is empty")
		return
	}

	sum := sha256.Sum256(image)
	digest := hex.EncodeToString(sum[:])

	// Keyed by digest, so uploading the same image twice is idempotent and two
	// different images can never share a name. The version is metadata, not
	// identity: vendors reuse version strings.
	key := firmwarePrefix + digest
	obj, err := s.opts.Firmware.Put(r.Context(), key, strings.NewReader(string(image)), map[string]string{
		"version":      version,
		"manufacturer": manufacturer,
		"sha256":       digest,
	})
	if err != nil {
		s.fail(w, "store firmware", err)
		return
	}

	s.log.Info("firmware stored",
		"version", version, "manufacturer", manufacturer,
		"bytes", len(image), "sha256", digest)

	writeJSON(w, http.StatusCreated, map[string]any{
		"firmware_id": digest, "version": version, "manufacturer": manufacturer,
		"bytes": obj.Size, "sha256": digest,
	})
}

// handleListFirmware lists stored packages.
func (s *Server) handleListFirmware(w http.ResponseWriter, r *http.Request) {
	if s.opts.Firmware == nil {
		writeError(w, http.StatusServiceUnavailable, "no firmware store configured")
		return
	}
	objs, err := s.opts.Firmware.List(r.Context(), firmwarePrefix, intParam(r, "limit", 100))
	if err != nil {
		s.fail(w, "list firmware", err)
		return
	}

	out := make([]map[string]any, 0, len(objs))
	for _, o := range objs {
		out = append(out, map[string]any{
			"firmware_id":  path.Base(o.Key),
			"version":      o.Meta["version"],
			"manufacturer": o.Meta["manufacturer"],
			"bytes":        o.Size,
			"uploaded_at":  o.StoredAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"firmware": out, "count": len(out)})
}

// buildUpgrade assembles an OTA command from a stored package.
//
// Separate from buildCommand because it needs I/O, and buildCommand is a pure
// function from a request to a message — which is what makes the dry run able
// to show exact bytes without touching anything.
func (s *Server) buildUpgrade(ctx context.Context, args map[string]any) (jt808.Body, error) {
	if s.opts.Firmware == nil {
		return nil, errors.New("no firmware store configured")
	}
	id, err := stringArg(args, "firmware_id")
	if err != nil {
		return nil, err
	}
	// The identifier is a digest and becomes part of a key, so it is checked
	// rather than trusted: anything else here is a path traversal attempt.
	if len(id) != sha256.Size*2 {
		return nil, errors.New("firmware_id must be a sha256 digest")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return nil, errors.New("firmware_id must be a sha256 digest")
	}

	rc, obj, err := s.opts.Firmware.Get(ctx, firmwarePrefix+id)
	if err != nil {
		return nil, fmt.Errorf("firmware %s: %w", id, err)
	}
	defer func() { _ = rc.Close() }()

	image, err := io.ReadAll(io.LimitReader(rc, maxFirmwareBytes))
	if err != nil {
		return nil, fmt.Errorf("read firmware %s: %w", id, err)
	}

	// Verify what was stored is what is about to be sent. A corrupted image
	// bricks a device in a truck, and the digest is already the key.
	sum := sha256.Sum256(image)
	if hex.EncodeToString(sum[:]) != id {
		return nil, fmt.Errorf("firmware %s does not match its digest", id)
	}

	manufacturer := obj.Meta["manufacturer"]
	if v, ok := args["manufacturer"].(string); ok && v != "" {
		manufacturer = v
	}
	version := obj.Meta["version"]
	if v, ok := args["version"].(string); ok && v != "" {
		version = v
	}
	if manufacturer == "" || version == "" {
		return nil, errors.New("stored firmware is missing its manufacturer or version")
	}

	return &jt808.UpgradePackage{
		Type:         jt808.UpgradeTerminal,
		Manufacturer: manufacturer,
		Version:      version,
		Package:      image,
	}, nil
}
