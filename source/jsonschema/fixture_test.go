package jsonschema

import (
	"testing"
	"time"
)

// The fixture mirrors the shapes of a ledger and a report written by an
// application: a record of findings with enum-valued fields, components held
// by name, a snapshot that embeds an unexported header, and a verdict.

type fixtureKind string

func (fixtureKind) JSONSchemaEnum() []fixtureKind {
	return []fixtureKind{"scan", "test", "referral"}
}

type fixtureTransition string

func (fixtureTransition) JSONSchemaEnum() []fixtureTransition {
	return []fixtureTransition{"opened", "fixed", "dismissed"}
}

type fixtureVerdict string

func (fixtureVerdict) JSONSchemaEnum() []fixtureVerdict {
	return []fixtureVerdict{"green", "referral", "red"}
}

type fixtureEvent struct {
	Finding    string            `json:"finding"`
	Transition fixtureTransition `json:"transition"`
	At         time.Time         `json:"at"`
}

type fixtureRecord struct {
	Kind   fixtureKind    `json:"kind"`
	Events []fixtureEvent `json:"events"`
}

type fixtureOwner struct {
	Name string `json:"name"`
}

type fixtureDetail struct {
	Path string `json:"path"`
	Line int    `json:"line"`
}

type fixtureComponent struct {
	Owner    *fixtureOwner  `json:"owner"`
	Detail   *fixtureDetail `json:"detail,omitempty"`
	Bytes    int64          `json:"bytes"`
	Coverage float64        `json:"coverage"`
	Updated  time.Time      `json:"updated"`
	Tags     []string       `json:"tags,omitempty"`
	Findings []fixtureEvent `json:"findings,omitempty"`
}

type fixtureHeader struct {
	Version int    `json:"version"`
	Tool    string `json:"tool"`
}

type fixtureSnapshot struct {
	fixtureHeader
	Components map[string]fixtureComponent `json:"components"`
	Counts     map[string]int              `json:"counts"`
}

type fixtureSummary struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
}

type fixtureReport struct {
	Verdict fixtureVerdict  `json:"verdict"`
	Summary *fixtureSummary `json:"summary"`
	Notes   []string        `json:"notes"`
}

type fixtureContract struct {
	Record   fixtureRecord   `json:"record"`
	Snapshot fixtureSnapshot `json:"snapshot"`
	Report   fixtureReport   `json:"report"`
}

func fixtureSamples() []fixtureContract {
	at := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	event := fixtureEvent{Finding: "F1", Transition: "opened", At: at}
	component := fixtureComponent{
		Owner: &fixtureOwner{Name: "core"}, Detail: &fixtureDetail{Path: "a.go", Line: 3},
		Bytes: 1 << 40, Coverage: 91.5, Updated: at, Tags: []string{"go"}, Findings: []fixtureEvent{event},
	}
	minimal := fixtureContract{
		Record:   fixtureRecord{Kind: "scan"},
		Snapshot: fixtureSnapshot{fixtureHeader: fixtureHeader{Version: 1}},
		Report:   fixtureReport{Verdict: "green"},
	}
	full := fixtureContract{
		Record: fixtureRecord{Kind: "referral", Events: []fixtureEvent{event, {Finding: "F2", Transition: "dismissed"}}},
		Snapshot: fixtureSnapshot{
			fixtureHeader: fixtureHeader{Version: 2, Tool: "lydite"},
			Components:    map[string]fixtureComponent{"core": component, "empty": {}},
			Counts:        map[string]int{"core": 4},
		},
		Report: fixtureReport{Verdict: "red", Summary: &fixtureSummary{Passed: 3, Failed: 1}, Notes: []string{"n"}},
	}
	return []fixtureContract{minimal, full}
}

func TestFixtureGeneratesAndItsSamplesValidate(t *testing.T) {
	if _, err := For[fixtureContract](); err != nil {
		t.Fatal(err)
	}
	conforms(t, fixtureSamples()...)
}

func TestFixtureEnumsAreInheritedAndPromotedFieldsFlattened(t *testing.T) {
	b, err := For[fixtureContract]()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		`{"record":{"kind":"","events":null},"snapshot":{"version":1,"tool":"","components":null,"counts":null},"report":{"verdict":"green","summary":null,"notes":null}}`,
		`{"record":{"kind":"scan","events":[{"finding":"F","transition":"reopened","at":"2026-12-05T09:00:00Z"}]},"snapshot":{"version":1,"tool":"","components":null,"counts":null},"report":{"verdict":"green","summary":null,"notes":null}}`,
		`{"record":{"kind":"scan","events":null},"snapshot":{"tool":"","components":null,"counts":null},"report":{"verdict":"green","summary":null,"notes":null}}`,
		`{"record":{"kind":"scan","events":null},"snapshot":{"version":1,"tool":"","components":null,"counts":null},"report":{"verdict":"amber","summary":null,"notes":null}}`,
	} {
		if err := validate(b, []byte(bad)); err == nil {
			t.Errorf("%s was accepted", bad)
		}
	}
}
