package monitor

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSummarize(t *testing.T) {
	m := Open(":memory:")
	defer m.Close()
	now := time.Date(2027, 1, 4, 12, 30, 0, 0, time.UTC)
	m.now = func() time.Time { return now }

	at := func(ago time.Duration) time.Time { return now.Add(-ago) }
	m.Record(Event{Time: at(3 * time.Hour), Org: "school", Channel: "whatsapp", Outcome: Answered, User: "2332••••567", Duration: 4 * time.Second, LLMCalls: 3, PromptTokens: 9000, CompletionTokens: 300, Cost: 0.004})
	m.Record(Event{Time: at(2 * time.Hour), Org: "school", Channel: "whatsapp", Outcome: Answered, User: "2332••••567", Duration: 8 * time.Second, LLMCalls: 2, Cost: 0.002})
	m.Record(Event{Time: at(90 * time.Minute), Org: "school", Channel: "whatsapp", Outcome: Paywall, User: "2332••••111"})
	m.Record(Event{Time: at(30 * time.Minute), Org: "school", Channel: "whatsapp", Outcome: AgentFailed, User: "2332••••567", LLMCalls: 1, LLMFailed: 1,
		Error: `get LLM response: OpenRouter returned HTTP 429: {"id":"gen-1767523312-aB9cD8eF7gH6"}`})
	m.Record(Event{Time: at(20 * time.Minute), Org: "school", Channel: "whatsapp", Outcome: AgentFailed, User: "2332••••111",
		Error: `get LLM response: OpenRouter returned HTTP 429: {"id":"gen-1767523999-zZ9cD8eF7gH6"}`})
	m.Record(Event{Time: at(10 * time.Minute), Org: "opk", Channel: "api", Outcome: Answered, Duration: 2 * time.Second})
	m.Record(Event{Time: at(5 * time.Minute), Channel: "whatsapp", Outcome: WebhookRefused, Error: "invalid signature"})
	m.Record(Event{Time: at(48 * time.Hour), Org: "school", Channel: "whatsapp", Outcome: Answered}) // outside 24h
	m.OrgChanged("school", false, errors.New("dial tcp: i/o timeout"))
	m.OrgChanged("school", true, nil)

	s, err := m.Summarize(context.Background(), "24h")
	if err != nil {
		t.Fatal(err)
	}
	tot := s.Totals
	if tot.Messages != 7 || tot.Answered != 3 || tot.Denied != 1 || tot.Failed != 3 {
		t.Fatalf("totals = %+v", tot)
	}
	if tot.Users != 2 || tot.LLMCalls != 6 || tot.LLMFailed != 1 || tot.PromptTokens != 9000 {
		t.Errorf("usage totals = %+v", tot)
	}
	if tot.P50ms != 4000 || tot.P95ms != 8000 {
		t.Errorf("percentiles = %d %d", tot.P50ms, tot.P95ms)
	}
	school := s.ByOrg["school"]
	if school == nil || school.Messages != 5 || school.Failed != 2 || school.FailureRate != 0.4 || school.Users != 2 {
		t.Fatalf("school = %+v", school)
	}
	if s.ByOrg["(unknown)"] == nil || s.ByOrg["(unknown)"].Failed != 1 {
		t.Errorf("rejected webhook not counted: %+v", s.ByOrg)
	}

	// The two 429s differ only in IDs, so they group together.
	if len(s.TopErrors) == 0 || s.TopErrors[0].Count != 2 || !strings.Contains(s.TopErrors[0].Error, "HTTP 429") {
		t.Fatalf("top errors = %+v", s.TopErrors)
	}
	if len(s.RecentFailures) != 3 || s.RecentFailures[0].Outcome != WebhookRefused {
		t.Errorf("recent failures = %+v", s.RecentFailures)
	}
	if len(s.Recent) != 7 || s.Recent[0].Time < s.Recent[1].Time {
		t.Errorf("recent should be newest first: %+v", s.Recent)
	}

	sum := 0
	for _, b := range s.Series {
		sum += b.Answered + b.Denied + b.Failed
	}
	if sum != 7 || len(s.Series) < 24 || len(s.Series) > 26 {
		t.Errorf("series: %d buckets, %d events", len(s.Series), sum)
	}
	if len(s.OrgEvents) != 2 || !s.OrgEvents[0].Up || s.OrgEvents[1].Error == "" {
		t.Errorf("org events = %+v", s.OrgEvents)
	}

	if _, err := m.Summarize(context.Background(), "1y"); err == nil {
		t.Error("want error for an unknown range")
	}
}

func TestLevels(t *testing.T) {
	for outcome, want := range map[string]string{
		Answered: LevelOK, Reset: LevelOK, PaymentReceived: LevelOK,
		NotRegistered: LevelDenied, Paywall: LevelDenied, Limit: LevelDenied,
		AgentFailed: LevelFailed, Unavailable: LevelFailed, SendFailed: LevelFailed,
		WebhookRefused: LevelFailed, UnknownNumber: LevelFailed, "something_new": LevelFailed,
	} {
		if got := Level(outcome); got != want {
			t.Errorf("Level(%s) = %s, want %s", outcome, got, want)
		}
	}
}

func TestOpenFallsBackToMemory(t *testing.T) {
	m := Open("/nonexistent-dir/monitor.db")
	defer m.Close()
	if m.Persistent {
		t.Fatal("should report memory-only")
	}
	m.Record(Event{Org: "x", Channel: "api", Outcome: Answered})
	s, err := m.Summarize(context.Background(), "1h")
	if err != nil || s.Totals.Messages != 1 {
		t.Fatalf("%v %+v", err, s)
	}
}

func TestNilMonitorRecordsNothing(t *testing.T) {
	var m *Monitor
	m.Record(Event{Outcome: Answered})
	m.OrgChanged("x", true, nil)
}
