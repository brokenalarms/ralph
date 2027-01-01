package claude

import (
	"encoding/json"
	"slices"
	"testing"
)

func schemaArg(t *testing.T, cfg RunConfig) string {
	t.Helper()
	args := agentArgs(cfg)
	i := slices.Index(args, "--json-schema")
	if i < 0 || i+1 >= len(args) {
		t.Fatalf("agent args carry no --json-schema: %v", args)
	}
	return args[i+1]
}

// The CLI enforces whatever schema it is given, so which one an agent is
// launched with decides whether a simulator report is required of it. A run
// that names none must get exactly the schema every agent has always had.
func TestAgentArgs_CompletionSchema(t *testing.T) {
	if got := schemaArg(t, RunConfig{}); got != CompletionSchema {
		t.Errorf("default schema = %q, want CompletionSchema", got)
	}
	if got := schemaArg(t, RunConfig{Schema: SimulatorCompletionSchema}); got != SimulatorCompletionSchema {
		t.Errorf("schema = %q, want the one the run was configured with", got)
	}
}

// The simulator schema is only worth having if the CLI will reject a result
// that leaves the report, or any of its three lists, out.
func TestSimulatorCompletionSchema_RequiresTheReportAndItsThreeLists(t *testing.T) {
	var schema struct {
		Required   []string `json:"required"`
		Properties struct {
			Simulator struct {
				Required []string `json:"required"`
			} `json:"simulator"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(SimulatorCompletionSchema), &schema); err != nil {
		t.Fatalf("SimulatorCompletionSchema is not valid JSON: %v", err)
	}
	if !slices.Contains(schema.Required, "simulator") {
		t.Errorf("simulator is not required: %v", schema.Required)
	}
	for _, list := range []string{"seen", "tested_only", "untried"} {
		if !slices.Contains(schema.Properties.Simulator.Required, list) {
			t.Errorf("simulator.%s is not required: %v", list, schema.Properties.Simulator.Required)
		}
	}
}

// The report an agent returns has to reach the loop intact, since the loop
// checks it and files it on the pull request.
func TestParseCompletion_CarriesTheSimulatorReport(t *testing.T) {
	log := `{"type":"result","subtype":"success","is_error":false,"session_id":"s1","structured_output":{"outcome":"changed","summary":"held the finish time","simulator":{"seen":[{"what":"Started a rest","screenshot":"/state/shots/rest.png"}],"tested_only":["The Lock Screen card"],"untried":["The haptic"]}}}`

	end, ok := parseCompletion(log)
	if !ok {
		t.Fatal("expected a completion")
	}
	report := end.Simulator
	if report == nil {
		t.Fatal("the completion lost its simulator report")
	}
	if len(report.Seen) != 1 || report.Seen[0].What != "Started a rest" || report.Seen[0].Screenshot != "/state/shots/rest.png" {
		t.Errorf("seen = %+v", report.Seen)
	}
	if !slices.Equal(report.TestedOnly, []string{"The Lock Screen card"}) || !slices.Equal(report.Untried, []string{"The haptic"}) {
		t.Errorf("tested_only = %v, untried = %v", report.TestedOnly, report.Untried)
	}
}

// A completion under the plain schema has no report, and that must read as
// "none" rather than as an empty one.
func TestParseCompletion_NoSimulatorReportUnderThePlainSchema(t *testing.T) {
	end, ok := parseCompletion(resultEventLine(OutcomeChanged, "fixed it", "s1"))
	if !ok {
		t.Fatal("expected a completion")
	}
	if end.Simulator != nil {
		t.Errorf("expected no simulator report, got %+v", end.Simulator)
	}
}
