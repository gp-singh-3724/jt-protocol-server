package httpapi_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gurpreetsingh/jt-protocol-server/internal/httpapi"
	"github.com/gurpreetsingh/jt-protocol-server/internal/store/blob"
)

func firmwareServer(t *testing.T) (*httpapi.Server, *blob.Memory) {
	t.Helper()
	store := blob.NewMemory(nil)
	srv := httpapi.New(httpapi.Config{}, httpapi.Options{
		Firmware: store,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return srv, store
}

func upload(t *testing.T, srv *httpapi.Server, query string, image []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodPost, "/api/v1/firmware?"+query, bytes.NewReader(image))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestFirmwareIsKeyedByItsDigest(t *testing.T) {
	t.Parallel()
	srv, store := firmwareServer(t)

	image := []byte("\x7fELF fake firmware image")
	sum := sha256.Sum256(image)
	want := hex.EncodeToString(sum[:])

	rec := upload(t, srv, "version=2.4.0&manufacturer=IKIO", image)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body)
	}

	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["firmware_id"] != want {
		t.Errorf("firmware_id = %v, want the sha256 %s", got["firmware_id"], want)
	}

	// Uploading the same image twice is the same object, so a retried upload
	// cannot fill the bucket with copies.
	if rec := upload(t, srv, "version=2.4.0&manufacturer=IKIO", image); rec.Code != http.StatusCreated {
		t.Fatalf("re-upload = %d", rec.Code)
	}
	if n := store.Len(); n != 1 {
		t.Errorf("store holds %d objects after two identical uploads, want 1", n)
	}
}

func TestFirmwareUploadRequiresVersionAndManufacturer(t *testing.T) {
	t.Parallel()
	srv, _ := firmwareServer(t)

	// A terminal refuses a package whose manufacturer is not its own, so an
	// upload without one produces a command that can only fail.
	for _, q := range []string{"", "version=2.4.0", "manufacturer=IKIO"} {
		if rec := upload(t, srv, q, []byte("image")); rec.Code != http.StatusBadRequest {
			t.Errorf("upload with %q = %d, want 400", q, rec.Code)
		}
	}
}

func TestFirmwareUploadRejectsAnEmptyImage(t *testing.T) {
	t.Parallel()
	srv, _ := firmwareServer(t)

	if rec := upload(t, srv, "version=2.4.0&manufacturer=IKIO", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("empty upload = %d, want 400", rec.Code)
	}
}

func TestOTAEndpointsAreHonestWhenNoStoreIsConfigured(t *testing.T) {
	t.Parallel()
	srv := httpapi.New(httpapi.Config{}, httpapi.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})

	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/firmware"},
		{http.MethodGet, "/api/v1/firmware"},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(""))
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		// 503, not 404: the endpoint exists and the dependency does not, which
		// is a different problem for whoever is reading the response.
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
}

func TestFirmwareListReportsWhatWasStored(t *testing.T) {
	t.Parallel()
	srv, _ := firmwareServer(t)

	upload(t, srv, "version=2.4.0&manufacturer=IKIO", []byte("image one"))
	upload(t, srv, "version=2.5.0&manufacturer=IKIO", []byte("image two"))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/firmware", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var got struct {
		Count    int `json:"count"`
		Firmware []struct {
			Version string `json:"version"`
			Bytes   int64  `json:"bytes"`
		} `json:"firmware"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Count != 2 {
		t.Fatalf("count = %d, want 2", got.Count)
	}
	versions := map[string]bool{}
	for _, f := range got.Firmware {
		versions[f.Version] = true
		if f.Bytes == 0 {
			t.Error("a listed image reports zero bytes")
		}
	}
	if !versions["2.4.0"] || !versions["2.5.0"] {
		t.Errorf("listed versions %v, want both", versions)
	}
}
