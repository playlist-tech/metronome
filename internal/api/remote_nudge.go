package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

const (
	remoteNudgePath        = "/v1/remote-tasks/nudge"
	remoteNudgeBodyLimit   = 64 << 10
	DefaultNudgeTaskField  = "task"
	DefaultNudgeHeader     = "X-Signature-256"
	DefaultNudgePrefix     = "sha256="
	remoteNudgeAcceptedMsg = `{"status":"accepted"}` + "\n"
)

type NudgeOptions struct {
	Secret          []byte
	TaskField       string
	SignatureHeader string
	SignaturePrefix string
}

type nudgeTaskKey struct{}

func (s *Service) RemoteNudge(options NudgeOptions) {
	if len(options.Secret) == 0 {
		s.nudge.Store(nil)
		return
	}
	if options.TaskField == "" {
		options.TaskField = DefaultNudgeTaskField
	}
	if options.SignatureHeader == "" {
		options.SignatureHeader = DefaultNudgeHeader
	}
	if options.SignaturePrefix == "" {
		options.SignaturePrefix = DefaultNudgePrefix
	}
	options.Secret = bytes.Clone(options.Secret)
	s.nudge.Store(&options)
}

func remoteNudgeRoute(r *http.Request) bool {
	return r.Method == http.MethodPost && r.URL.Path == remoteNudgePath
}

func writeNudgeResponse(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_, _ = io.WriteString(w, remoteNudgeAcceptedMsg)
}

func (s *Service) authenticateNudge(w http.ResponseWriter, r *http.Request) *http.Request {
	options := s.nudge.Load()
	if options == nil || len(r.Header.Values("Authorization")) != 0 || r.Header.Get("X-Metronome-Board") != "" || len(r.Header.Values(options.SignatureHeader)) != 1 {
		writeNudgeResponse(w)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, remoteNudgeBodyLimit+1))
	if err != nil || len(body) > remoteNudgeBodyLimit {
		writeNudgeResponse(w)
		return nil
	}
	hexSum, prefixed := strings.CutPrefix(r.Header.Get(options.SignatureHeader), options.SignaturePrefix)
	got, err := hex.DecodeString(hexSum)
	mac := hmac.New(sha256.New, options.Secret)
	mac.Write(body)
	if !prefixed || err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		writeNudgeResponse(w)
		return nil
	}
	var fields map[string]json.RawMessage
	task := ""
	if json.Unmarshal(body, &fields) == nil {
		task = nudgeTaskID(fields[options.TaskField])
	}
	return r.WithContext(context.WithValue(r.Context(), nudgeTaskKey{}, task))
}

// nudgeTaskID reads the task field as a JSON string, or as a JSON number in its literal form (so
// {"task":12345} is task "12345"). Any other value, including null, yields "", which matches no run.
func nudgeTaskID(raw json.RawMessage) string {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return ""
	}
}

func (s *server) nudgeRemoteTask(w http.ResponseWriter, r *http.Request) {
	if task, ok := r.Context().Value(nudgeTaskKey{}).(string); ok && s.eng != nil {
		_, _ = s.eng.NudgeRemoteTask(r.Context(), task)
	}
	writeNudgeResponse(w)
}
