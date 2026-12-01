// Package api serves Jetlag's operations as JSON over HTTP and provides the
// matching client. The wire format is documented in docs/api.md.
package api

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"gitlab.techtailors.net/slopkit/jetlag/internal/control"
)

// Server is an http.Handler for the Jetlag API.
type Server struct {
	// Controller runs the operations.
	Controller control.Controller
	// Token, if set, is the bearer token every request except /healthz must
	// present. Without a token the server accepts only requests whose Host is
	// a loopback name, so a web page cannot reach it through DNS rebinding.
	Token string
	// Version is reported by /healthz.
	Version string
}

// maxBody caps a request body. Requests are a few hundred bytes.
const maxBody = 64 << 10

// Handler returns the routed handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /v1/resolve", s.guard(s.resolve))
	mux.HandleFunc("GET /v1/status", s.guard(s.status))
	mux.HandleFunc("POST /v1/shift", s.guard(s.shift))
	mux.HandleFunc("POST /v1/freeze", s.guard(s.freeze))
	mux.HandleFunc("POST /v1/unfreeze", s.guard(s.unfreeze))
	mux.HandleFunc("POST /v1/advance", s.guard(s.advance))
	mux.HandleFunc("POST /v1/reset", s.guard(s.reset))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, &control.Error{Code: "not_found", Message: "no such endpoint: " + r.Method + " " + r.URL.Path})
	})
	return mux
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.Handler().ServeHTTP(w, r) }

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.Version})
}

// guard authenticates a request.
func (s *Server) guard(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.Token != "" {
			got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(s.Token)) != 1 {
				w.Header().Set("WWW-Authenticate", `Bearer realm="jetlag"`)
				writeError(w, http.StatusUnauthorized, &control.Error{Code: "unauthorized", Message: "missing or wrong bearer token"})
				return
			}
		} else if !loopbackHost(r.Host) {
			writeError(w, http.StatusForbidden, &control.Error{Code: "forbidden", Message: "without a token Jetlag answers only to a loopback Host header"})
			return
		}
		if r.Method == http.MethodPost && !isJSON(r.Header.Get("Content-Type")) {
			writeError(w, http.StatusUnsupportedMediaType, &control.Error{Code: control.CodeInvalid, Message: "POST bodies must be application/json"})
			return
		}
		next(w, r)
	}
}

func isJSON(ct string) bool {
	ct, _, _ = strings.Cut(ct, ";")
	return strings.EqualFold(strings.TrimSpace(ct), "application/json")
}

func loopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (s *Server) resolve(w http.ResponseWriter, r *http.Request) {
	res, err := s.Controller.Resolve(r.Context(), control.TargetRequest{Target: queryTarget(r)})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	res, err := s.Controller.Status(r.Context(), control.TargetRequest{Target: queryTarget(r)})
	writeResult(w, res, err)
}

func queryTarget(r *http.Request) string {
	q, _ := url.ParseQuery(r.URL.RawQuery)
	return q.Get("target")
}

func (s *Server) shift(w http.ResponseWriter, r *http.Request) {
	var req control.ShiftRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.Controller.Shift(r.Context(), req)
	writeResult(w, res, err)
}

func (s *Server) freeze(w http.ResponseWriter, r *http.Request) {
	var req control.FreezeRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.Controller.Freeze(r.Context(), req)
	writeResult(w, res, err)
}

func (s *Server) unfreeze(w http.ResponseWriter, r *http.Request) {
	var req control.TargetRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.Controller.Unfreeze(r.Context(), req)
	writeResult(w, res, err)
}

func (s *Server) advance(w http.ResponseWriter, r *http.Request) {
	var req control.AdvanceRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.Controller.Advance(r.Context(), req)
	writeResult(w, res, err)
}

func (s *Server) reset(w http.ResponseWriter, r *http.Request) {
	var req control.TargetRequest
	if !decode(w, r, &req) {
		return
	}
	res, err := s.Controller.Reset(r.Context(), req)
	writeResult(w, res, err)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, &control.Error{Code: control.CodeInvalid, Message: "invalid JSON body: " + err.Error()})
		return false
	}
	if dec.More() {
		writeError(w, http.StatusBadRequest, &control.Error{Code: control.CodeInvalid, Message: "invalid JSON body: trailing data"})
		return false
	}
	return true
}

// ResultStatus maps an operation Result to an HTTP status:
//
//	200  every process succeeded (or the Target is empty)
//	207  some processes failed, some succeeded
//	403  every process failed with permission_denied
//	500  every process failed otherwise
func ResultStatus(r *control.Result) int {
	failed := r.Failed()
	switch {
	case failed == 0:
		return http.StatusOK
	case failed < len(r.Processes):
		return http.StatusMultiStatus
	}
	for _, p := range r.Processes {
		if p.Error == nil || p.Error.Code != "permission_denied" {
			return http.StatusInternalServerError
		}
	}
	return http.StatusForbidden
}

func writeResult(w http.ResponseWriter, res *control.Result, err error) {
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, ResultStatus(res), res)
}

// errorStatus maps a request-level error code to an HTTP status.
func errorStatus(code string) int {
	switch code {
	case control.CodeNotFound:
		return http.StatusNotFound
	case control.CodeUnsupported:
		return http.StatusNotImplemented
	default:
		return http.StatusBadRequest
	}
}

func writeErr(w http.ResponseWriter, err error) {
	var ce *control.Error
	if errors.As(err, &ce) {
		writeError(w, errorStatus(ce.Code), ce)
		return
	}
	writeError(w, http.StatusInternalServerError, &control.Error{Code: "internal", Message: err.Error()})
}

func writeError(w http.ResponseWriter, status int, e *control.Error) {
	writeJSON(w, status, struct {
		Error *control.Error `json:"error"`
	}{e})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
