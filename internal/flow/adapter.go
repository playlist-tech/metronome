package flow

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

type AdapterVerdict string

const (
	VerdictDone        AdapterVerdict = "done"
	VerdictFailed      AdapterVerdict = "failed"
	VerdictNeedsPerson AdapterVerdict = "needs_person"
	VerdictWaiting     AdapterVerdict = "waiting"
)

type AdapterResult struct {
	Verdict  AdapterVerdict `json:"verdict"`
	Evidence []string       `json:"evidence,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Ask      string         `json:"ask,omitempty"`
}

const (
	maxAdapterEvidence  = 20
	maxAdapterLinkBytes = 2000
	maxAdapterTextBytes = 500
)

func (r AdapterResult) validate() error {
	switch r.Verdict {
	case VerdictDone, VerdictFailed, VerdictNeedsPerson, VerdictWaiting:
	default:
		return fail(CodeInvalid, "verdict must be done, failed, needs_person or waiting")
	}
	if err := validateEvidenceLinks(r.Evidence); err != nil {
		return err
	}
	for _, field := range []struct{ name, text string }{{"reason", r.Reason}, {"ask", r.Ask}} {
		if !singleLineText(field.text, maxAdapterTextBytes) {
			return fail(CodeInvalid, "%s must be single-line text of at most %d bytes", field.name, maxAdapterTextBytes)
		}
		if HoldsRunToken(field.text) {
			return fail(CodeInvalid, "%s must not contain a run credential", field.name)
		}
	}
	return nil
}

func validateEvidenceLinks(links []string) error {
	if len(links) > maxAdapterEvidence {
		return fail(CodeInvalid, "at most %d evidence links", maxAdapterEvidence)
	}
	for _, link := range links {
		parsed, err := url.Parse(link)
		if len(link) > maxAdapterLinkBytes || err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || HoldsRunToken(link) {
			return fail(CodeInvalid, "evidence %q must be an absolute HTTP(S) URL of at most %d bytes without credentials", link, maxAdapterLinkBytes)
		}
	}
	return nil
}

func singleLineText(text string, limit int) bool {
	return len(text) <= limit && utf8.ValidString(text) && !strings.ContainsFunc(text, unicode.IsControl)
}
