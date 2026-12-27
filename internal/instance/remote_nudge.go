package instance

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jystringfellow/metronome/internal/validation"
)

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

const (
	DefaultRemoteNudgeCheck = 5 * time.Second
	maxRemoteNudgeCheck     = time.Minute
)

var reservedNudgeHeaders = []string{"Authorization", "X-Metronome-Board"}

type RemoteNudge struct {
	TaskField       string `json:"task_field,omitempty"`
	SignatureHeader string `json:"signature_header,omitempty"`
	SignaturePrefix string `json:"signature_prefix,omitempty"`
	CheckEvery      string `json:"check_every,omitempty"`
}

func (n *RemoteNudge) CheckInterval() time.Duration {
	if n == nil || n.CheckEvery == "" {
		return DefaultRemoteNudgeCheck
	}
	interval, err := time.ParseDuration(n.CheckEvery)
	if err != nil || interval <= 0 || interval > maxRemoteNudgeCheck {
		return DefaultRemoteNudgeCheck
	}
	return interval
}

func (n *RemoteNudge) Check(issues *validation.Issues) {
	if n == nil {
		return
	}
	add := func(field, message string) bool {
		return issues.Add("remote_nudge."+field, fmt.Errorf("remote_nudge.%s %s", field, message), message)
	}
	if len(n.TaskField) > 128 || strings.ContainsFunc(n.TaskField, unicode.IsControl) {
		if add("task_field", "must be at most 128 characters without control characters") {
			return
		}
	}
	header := n.SignatureHeader
	if header != "" && (len(header) > 128 || !headerName.MatchString(header)) {
		if add("signature_header", "must be an HTTP header name of letters, digits and hyphens") {
			return
		}
	}
	for _, reserved := range reservedNudgeHeaders {
		if strings.EqualFold(header, reserved) {
			if add("signature_header", "must not be "+reserved+", which the nudge route refuses on every request") {
				return
			}
			break
		}
	}
	if len(n.SignaturePrefix) > 64 || strings.ContainsFunc(n.SignaturePrefix, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		if add("signature_prefix", "must be at most 64 characters without whitespace or control characters") {
			return
		}
	}
	if n.CheckEvery != "" {
		if interval, err := time.ParseDuration(n.CheckEvery); err != nil || interval <= 0 || interval > maxRemoteNudgeCheck {
			add("check_every", "must be a positive duration of at most 1m")
		}
	}
}
