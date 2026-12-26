package admin

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/fxamacker/cbor/v2"
	"github.com/iceyio/go-proxy-server/internal/proxy"
)

// HealthResponse is returned by GET /healthz.
type HealthResponse struct {
	Status string `json:"status" cbor:"status"`
}

// Snapshotter provides a serializable view of the active routing table.
type Snapshotter interface {
	Snapshot() proxy.Snapshot
}

// NewHandler returns an HTTP handler for the admin API supporting JSON by
// default and CBOR via Accept: application/cbor content negotiation.
func NewHandler(router Snapshotter) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeNegotiated(w, r, http.StatusOK, HealthResponse{Status: "ok"})
	})
	mux.HandleFunc("GET /routes", func(w http.ResponseWriter, r *http.Request) {
		writeNegotiated(w, r, http.StatusOK, router.Snapshot())
	})
	return mux
}

func writeNegotiated(w http.ResponseWriter, r *http.Request, status int, v any) {
	w.Header().Set("Vary", "Accept")
	if acceptsCBOR(r.Header.Get("Accept")) {
		data, err := cbor.Marshal(v)
		if err != nil {
			http.Error(w, "encode cbor failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/cbor")
		w.WriteHeader(status)
		_, _ = w.Write(data)
		return
	}

	data, err := json.Marshal(v)
	if err != nil {
		http.Error(w, "encode json failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(data)
}

func acceptsCBOR(accept string) bool {
	if accept == "" {
		return false
	}

	var (
		hasCBOR, hasJSON       bool
		hasAppWild, hasAnyWild bool
		cborQ, jsonQ           float64
		appWildQ, anyWildQ     float64
	)

	for part := range strings.SplitSeq(accept, ",") {
		part = strings.TrimSpace(part)
		mediaType, params, _ := strings.Cut(part, ";")
		mediaType = strings.ToLower(strings.TrimSpace(mediaType))

		q, ok := parseQuality(params)
		if !ok {
			continue
		}

		switch mediaType {
		case "application/cbor":
			if !hasCBOR || q > cborQ {
				hasCBOR = true
				cborQ = q
			}
		case "application/json":
			if !hasJSON || q > jsonQ {
				hasJSON = true
				jsonQ = q
			}
		case "application/*":
			if !hasAppWild || q > appWildQ {
				hasAppWild = true
				appWildQ = q
			}
		case "*/*":
			if !hasAnyWild || q > anyWildQ {
				hasAnyWild = true
				anyWildQ = q
			}
		}
	}

	if !hasCBOR || cborQ <= 0 {
		return false
	}
	if hasJSON {
		return cborQ > jsonQ
	}
	var wildQ float64
	if hasAppWild {
		wildQ = appWildQ
	} else if hasAnyWild {
		wildQ = anyWildQ
	}
	return cborQ >= wildQ
}

func parseQuality(params string) (float64, bool) {
	q := 1.0
	for p := range strings.SplitSeq(params, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(p), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), "q") {
			continue
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil || math.IsNaN(parsed) || parsed < 0 || parsed > 1 {
			return 0, false
		}
		q = parsed
	}
	return q, true
}
