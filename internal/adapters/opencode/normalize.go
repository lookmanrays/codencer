package opencode

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"agent-bridge/internal/adapters/common"
	"agent-bridge/internal/domain"
)

type runEvent struct {
	Type  string          `json:"type"`
	Part  json.RawMessage `json:"part"`
	Error json.RawMessage `json:"error"`
}

type textPart struct {
	Type string `json:"type"`
	Text string `json:"text"`
	Time struct {
		End *int64 `json:"end"`
	} `json:"time"`
}

// maxEventBytes bounds one JSON event. Tool events embed command output.
const maxEventBytes = 16 * 1024 * 1024

type finishPart struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

type eventSummary struct {
	lastText   string
	eventError string
	// finished is true when the most recent step ended.
	finished     bool
	finishReason string
	streamError  string
}

// incompleteReason explains why the stream does not prove completion, or
// returns "" when it does. OpenCode ends every model step with step_finish;
// "tool-calls" means another step must follow.
func (s eventSummary) incompleteReason() string {
	switch {
	case s.streamError != "":
		return "OpenCode event stream could not be read: " + s.streamError
	case !s.finished:
		return "OpenCode exited without reporting that the task finished."
	}
	switch s.finishReason {
	case "tool-calls":
		return "OpenCode exited after a tool call without finishing the task."
	case "stop":
		return ""
	default:
		return fmt.Sprintf("OpenCode stopped before finishing the task (reason: %s).", s.finishReason)
	}
}

func parseEvents(stdoutPath string) eventSummary {
	var summary eventSummary
	file, err := os.Open(stdoutPath)
	if err != nil {
		summary.streamError = "stdout log is not readable"
		return summary
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), maxEventBytes)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		var event runEvent
		if err := json.Unmarshal(line, &event); err != nil {
			// Informational lines are tolerated; a broken event is not.
			if bytes.HasPrefix(line, []byte("{")) {
				summary.streamError = "malformed or truncated event"
			}
			continue
		}
		switch event.Type {
		case "step_start":
			summary.finished = false
		case "step_finish":
			var part finishPart
			if json.Unmarshal(event.Part, &part) != nil || part.Type != "step-finish" || strings.TrimSpace(part.Reason) == "" {
				summary.streamError = "malformed step_finish event"
				continue
			}
			summary.finished = true
			summary.finishReason = part.Reason
		case "text":
			var part textPart
			if json.Unmarshal(event.Part, &part) == nil && part.Type == "text" && part.Time.End != nil && strings.TrimSpace(part.Text) != "" {
				summary.lastText = strings.TrimSpace(part.Text)
			}
		case "error":
			summary.eventError = firstNonEmpty(eventErrorMessage(event.Error), "OpenCode reported an execution error.")
		}
	}
	if err := scanner.Err(); err != nil {
		summary.streamError = err.Error()
	}
	return summary
}

func eventErrorMessage(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "OpenCode reported an execution error."
	}
	var stringValue string
	if json.Unmarshal(raw, &stringValue) == nil && strings.TrimSpace(stringValue) != "" {
		return strings.TrimSpace(stringValue)
	}
	var object struct {
		Message string `json:"message"`
		Data    struct {
			Message string `json:"message"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &object) == nil {
		return firstNonEmpty(object.Data.Message, object.Message)
	}
	return "OpenCode reported an execution error."
}

func normalizeResult(attemptID string, artifacts []*domain.Artifact, isSimulation bool) (*domain.ResultSpec, error) {
	var resultPath string
	for _, artifact := range artifacts {
		if artifact.Type == domain.ArtifactTypeResultJSON {
			resultPath = artifact.Path
			break
		}
	}
	if resultPath == "" {
		if isSimulation {
			return &domain.ResultSpec{Version: "v1", AttemptID: attemptID, Adapter: AdapterID, State: domain.StepStateCompleted, Summary: "Simulation: OpenCode adapter relay completed successfully.", IsSimulation: true}, nil
		}
		return &domain.ResultSpec{Version: "v1", AttemptID: attemptID, Adapter: AdapterID, State: domain.StepStateFailedTerminal, Summary: "Bridge Interface Error: OpenCode finished but failed to produce result.json."}, nil
	}

	data, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, fmt.Errorf("read OpenCode result: %w", err)
	}
	var result domain.ResultSpec
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, fmt.Errorf("decode OpenCode result: %w", err)
	}
	result.Version = "v1"
	result.AttemptID = attemptID
	result.Adapter = AdapterID
	result.IsSimulation = isSimulation || common.ResultLooksSimulated(AdapterID, &result)
	result.UpdatedAt = time.Now().UTC()
	if result.Artifacts == nil {
		result.Artifacts = make(map[string]string)
	}
	for _, artifact := range artifacts {
		result.Artifacts[artifact.Name] = artifact.Path
		if artifact.Type == domain.ArtifactTypeStdout {
			result.RawOutputRef = artifact.Path
		}
	}
	if result.State == "" {
		result.State = domain.StepStateFailedTerminal
		result.Summary = "Bridge Interface Error: OpenCode result missing state."
	}
	return &result, nil
}
