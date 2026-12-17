package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const (
	askFileName  = "ask.json"
	maxAskFile   = 64 * 1024
	refusedAsk   = "ask file contained a credential"
	invalidAsk   = "invalid ask in $METRONOME_ASK_FILE"
	askFileError = "ask file must contain one JSON object with known fields"
)

func askPath(outputPath string) string {
	return filepath.Join(filepath.Dir(outputPath), askFileName)
}

func readAsk(path string, checks ...func(string) bool) (api.FlagRequest, bool, error) {
	var ask api.FlagRequest
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return ask, false, nil
	}
	if err != nil {
		return ask, false, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAskFile+1))
	if err != nil {
		return ask, false, err
	}
	if err := checkArtifact(data, checks...); err != nil {
		return ask, true, err
	}
	if len(data) > maxAskFile {
		return ask, true, fmt.Errorf("ask file must be at most 64 KiB")
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return ask, false, nil
	}
	if !utf8.Valid(data) {
		return ask, true, fmt.Errorf("ask file must be valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if trimmed[0] != '{' || dec.Decode(&ask) != nil || dec.Decode(new(any)) != io.EOF {
		return api.FlagRequest{}, true, errors.New(askFileError)
	}
	if ask.Subject != (flow.Subject{}) {
		return api.FlagRequest{}, true, fmt.Errorf("ask file must not name a subject; the ask is raised on the run")
	}
	return ask, true, nil
}

func stageOutputVar(b brief) string {
	switch {
	case b.Plan != nil:
		return "$METRONOME_PLAN_FILE"
	case b.Release != nil:
		return "$METRONOME_RELEASE_FILE"
	case b.Refine != nil:
		return "$METRONOME_REFINE_FILE"
	}
	return "$METRONOME_BRANCH_FILE"
}

func outputWritten(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && len(bytes.TrimSpace(data)) > 0
}

func (a *app) runTokenArtifact(b brief) func(string) bool {
	return func(value string) bool {
		return a.unsafeArtifact(value) || (b.runToken != "" && strings.Contains(value, b.runToken))
	}
}

type askWithOutputError struct{ output string }

func (err askWithOutputError) Error() string {
	return "both $METRONOME_ASK_FILE and " + err.output + " were written"
}

func checkRunAsk(b brief, outputPath string, unsafe func(string) bool) (*api.FlagRequest, error) {
	ask, present, err := readAsk(askPath(outputPath), unsafe)
	if err != nil || !present {
		return nil, err
	}
	if outputWritten(outputPath) {
		return nil, askWithOutputError{output: stageOutputVar(b)}
	}
	return &ask, nil
}

func (a *app) collectRunAsk(b brief, outputPath string) (*api.FlagRequest, string) {
	ask, err := checkRunAsk(b, outputPath, a.runTokenArtifact(b))
	var both askWithOutputError
	switch {
	case errors.Is(err, errArtifactCredential):
		fmt.Fprintln(a.errOut, "metronome run: $METRONOME_ASK_FILE contains a credential (a run token or GitHub token); not raising it")
		return nil, refusedAsk
	case errors.As(err, &both):
		fmt.Fprintf(a.errOut, "metronome run: refused the ask: %s; a run raises an ask or reports its output, not both\n", both)
		return nil, both.Error()
	case err != nil:
		fmt.Fprintln(a.errOut, "metronome run: invalid ask:", a.redact(err.Error()))
		return nil, invalidAsk
	}
	return ask, ""
}

func flagClose(runID string, ask api.FlagRequest) runClose {
	return runClose{runID: runID, action: "flag", target: runID, wanted: "raise an ask", message: fmt.Sprintf("raised %s ask on %s", ask.Ask, runID), body: ask}
}
