package instance

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/jystringfellow/metronome/internal/validation"
)

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]+$`)

var reservedNudgeHeaders = []string{"Authorization", "X-Metronome-Board"}

type RemoteNudge struct {
	TaskField       string `json:"task_field,omitempty"`
	SignatureHeader string `json:"signature_header,omitempty"`
	SignaturePrefix string `json:"signature_prefix,omitempty"`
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
		add("signature_prefix", "must be at most 64 characters without whitespace or control characters")
	}
}
