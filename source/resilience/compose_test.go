package resilience_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"go.vipengele.org/resilience"
)

// tracePolicy records when its Do is entered and left, in a trace shared with other policies.
type tracePolicy struct {
	name  string
	trace *[]string
}

func (p tracePolicy) Name() string { return p.name }

func (p tracePolicy) Do(ctx context.Context, op func(context.Context) error) error {
	*p.trace = append(*p.trace, p.name+" in")
	err := op(ctx)
	*p.trace = append(*p.trace, p.name+" out")
	return err
}

func TestComposeWrapsTheFirstMemberOutermost(t *testing.T) {
	t.Parallel()

	var trace []string
	a, b, c := tracePolicy{"a", &trace}, tracePolicy{"b", &trace}, tracePolicy{"c", &trace}

	p, err := resilience.Compose(a, b, c)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Name(); got != "a>b>c" {
		t.Errorf("Name() = %q, want a>b>c", got)
	}

	errOp := errors.New("op")
	got := p.Do(context.Background(), func(context.Context) error {
		trace = append(trace, "op")
		return errOp
	})
	if got != errOp {
		t.Errorf("Do() = %v, want the error of the operation", got)
	}
	want := []string{"a in", "b in", "c in", "op", "c out", "b out", "a out"}
	if !slices.Equal(trace, want) {
		t.Errorf("trace = %v, want %v", trace, want)
	}
}

func TestComposeOfOneMemberIsTheMember(t *testing.T) {
	t.Parallel()

	var trace []string
	a := tracePolicy{"a", &trace}
	p, err := resilience.Compose(a)
	if err != nil {
		t.Fatal(err)
	}
	if p != resilience.Policy(a) {
		t.Errorf("Compose(a) = %v, want a", p)
	}
}

func TestComposeRejectsNoMembersAndNilMembers(t *testing.T) {
	t.Parallel()

	var trace []string
	tests := []struct {
		name    string
		members []resilience.Policy
	}{
		{"none", nil},
		{"nil first", []resilience.Policy{nil, tracePolicy{"a", &trace}}},
		{"nil last", []resilience.Policy{tracePolicy{"a", &trace}, nil}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := resilience.Compose(tt.members...)
			var cfgErr *resilience.ConfigError
			if !errors.As(err, &cfgErr) || cfgErr.Policy != "compose" {
				t.Fatalf("err = %v, want a *ConfigError for compose", err)
			}
			if p != nil {
				t.Errorf("policy = %v, want nil", p)
			}
		})
	}
}

func TestComposeAllowsDuplicatesAndNestedComposes(t *testing.T) {
	t.Parallel()

	var trace []string
	a, b := tracePolicy{"a", &trace}, tracePolicy{"b", &trace}
	inner, err := resilience.Compose(a, b)
	if err != nil {
		t.Fatal(err)
	}
	p, err := resilience.Compose(a, inner)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Name(); got != "a>a>b" {
		t.Errorf("Name() = %q, want a>a>b", got)
	}
	if err := p.Do(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	want := []string{"a in", "a in", "b in", "b out", "a out", "a out"}
	if !slices.Equal(trace, want) {
		t.Errorf("trace = %v, want %v", trace, want)
	}
}
