package media

import (
	"encoding/json"
	"math/rand/v2"
	"net/http"
)

// writeJSONResponse writes a JSON body with the right content type.
func writeJSONResponse(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// randIntn returns a value in [0,n).
//
// A session handle is not a secret: it is a short-lived opaque reference scoped
// to one relay process, and knowing one lets a caller tear down a stream they
// could already tear down by closing their own connection.
//
//nolint:gosec // G404: a session handle is not a secret — see the doc comment above
func randIntn(n int) int { return rand.IntN(n) }
