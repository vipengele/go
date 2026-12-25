package health

import (
	"bytes"
	"net/http"
	"strconv"

	"go.vipengele.org/commons/envelope"
)

// statusSchema is the schema version of the /status envelope.
const statusSchema = 1

// Handler returns the http.Handler that answers the health routes. Each request takes a snapshot
// under its own context: it shares the run of a check in progress for another request and starts
// the others. A client that goes away ends its own request, never a run other requests share.
//
//   - /livez runs only the Liveness checks, a check of both kinds included, and answers 200 with
//     "ok" when they all pass and 503 with "down" otherwise. A Readiness check never runs for it,
//     so a slow or failing dependency neither delays nor fails the probe that decides a restart.
//   - /readyz runs every check and answers 200 when the snapshot is ready and 503 otherwise, with
//     its overall status: "ok", "unready" or "down".
//   - Both write their status and a newline as text/plain.
//   - /status always answers 200 with the snapshot as an application/json envelope whose first key
//     is "schema". It alone calls the UpdateReporter, and carries its result as "update"; /livez
//     and /readyz never call it, so a slow reporter delays no probe.
//
// Any other path answers 404 and any method but GET and HEAD answers 405 with an Allow header. A
// HEAD request gets the headers of the GET response and no body. Every response carries
// "Cache-Control: no-store" and "X-Content-Type-Options: nosniff", so no browser sniffs a body as
// HTML. The handler mounts no prefix: a consumer that serves it under one
// strips the prefix first, and decides who may reach it.
func (h *Health) Handler() http.Handler {
	return http.HandlerFunc(h.serveHTTP)
}

func (h *Health) serveHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")

	var route func(Snapshot) (int, string)
	var only []Kind
	switch r.URL.Path {
	case "/livez":
		only = []Kind{Liveness}
		route = func(s Snapshot) (int, string) { return probeCode(s.Live), string(s.Status) + "\n" }
	case "/readyz":
		route = func(s Snapshot) (int, string) { return probeCode(s.Ready), string(s.Status) + "\n" }
	case "/status":
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	// A probe's snapshot never calls the UpdateReporter; only /status, whose route is nil, does.
	var snap Snapshot
	if route != nil {
		snap = h.SnapshotOf(r.Context(), only...)
	} else {
		snap = h.Snapshot(r.Context())
	}
	code, contentType := http.StatusOK, "application/json"
	var body bytes.Buffer
	if route != nil {
		var text string
		code, text = route(snap)
		contentType = "text/plain; charset=utf-8"
		body.WriteString(text)
	} else if err := envelope.Write(&body, statusSchema, snap); err != nil {
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(body.Len()))
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter -- the body is a status word as text/plain or JSON as application/json, both sent with nosniff, never HTML
		_, _ = w.Write(body.Bytes())
	}
}

// probeCode is 200 for a probe that holds and 503 for one that does not.
func probeCode(ok bool) int {
	if ok {
		return http.StatusOK
	}
	return http.StatusServiceUnavailable
}
