package spec_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"go.vipengele.org/cli/spec"
)

func TestFlagMetadata(t *testing.T) {
	tests := []struct {
		name          string
		flag          spec.Flag
		wantName      string
		wantShorthand string
		wantUsage     string
		wantKind      spec.FlagKind
		wantDefault   any
		wantInherited bool
	}{
		{
			name:     "bool without options",
			flag:     spec.BoolFlag("json", "print JSON"),
			wantName: "json", wantUsage: "print JSON", wantKind: spec.BoolKind, wantDefault: false,
		},
		{
			name:     "bool with every option",
			flag:     spec.BoolFlag("verbose", "log more", spec.Shorthand("v"), spec.Inherited(), spec.Default(true)),
			wantName: "verbose", wantShorthand: "v", wantUsage: "log more", wantKind: spec.BoolKind,
			wantDefault: true, wantInherited: true,
		},
		{
			name:     "string with default",
			flag:     spec.StringFlag("output", "output format", spec.Shorthand("o"), spec.Default("text")),
			wantName: "output", wantShorthand: "o", wantUsage: "output format", wantKind: spec.StringKind,
			wantDefault: "text",
		},
		{
			name:     "int with default",
			flag:     spec.IntFlag("retries", "attempts", spec.Default(3), spec.Inherited()),
			wantName: "retries", wantUsage: "attempts", wantKind: spec.IntKind, wantDefault: 3,
			wantInherited: true,
		},
		{
			name:     "duration without options",
			flag:     spec.DurationFlag("timeout", "how long"),
			wantName: "timeout", wantUsage: "how long", wantKind: spec.DurationKind, wantDefault: time.Duration(0),
		},
		{
			name:     "duration with default",
			flag:     spec.DurationFlag("timeout", "how long", spec.Default(30*time.Second)),
			wantName: "timeout", wantUsage: "how long", wantKind: spec.DurationKind, wantDefault: 30 * time.Second,
		},
		{
			name:     "string slice without options",
			flag:     spec.StringSliceFlag("files", "inputs"),
			wantName: "files", wantUsage: "inputs", wantKind: spec.StringSliceKind, wantDefault: []string(nil),
		},
		{
			name:     "string slice with default",
			flag:     spec.StringSliceFlag("files", "inputs", spec.Default([]string{"a", "b"})),
			wantName: "files", wantUsage: "inputs", wantKind: spec.StringSliceKind, wantDefault: []string{"a", "b"},
		},
		{
			name:     "string slice with an empty default",
			flag:     spec.StringSliceFlag("files", "inputs", spec.Default([]string{})),
			wantName: "files", wantUsage: "inputs", wantKind: spec.StringSliceKind, wantDefault: []string(nil),
		},
		{
			name:     "string array with default",
			flag:     spec.StringArrayFlag("header", "headers", spec.Default([]string{"a,b"})),
			wantName: "header", wantUsage: "headers", wantKind: spec.StringArrayKind, wantDefault: []string{"a,b"},
		},
		{
			name:     "int64 without options",
			flag:     spec.Int64Flag("size", "bytes"),
			wantName: "size", wantUsage: "bytes", wantKind: spec.Int64Kind, wantDefault: int64(0),
		},
		{
			name:     "int64 with default",
			flag:     spec.Int64Flag("size", "bytes", spec.Default(int64(5))),
			wantName: "size", wantUsage: "bytes", wantKind: spec.Int64Kind, wantDefault: int64(5),
		},
		{
			name:     "nil option is ignored",
			flag:     spec.IntFlag("count", "how many", nil),
			wantName: "count", wantUsage: "how many", wantKind: spec.IntKind, wantDefault: 0,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := tc.flag
			if got := f.Name(); got != tc.wantName {
				t.Errorf("Name() = %q, want %q", got, tc.wantName)
			}
			if got := f.Shorthand(); got != tc.wantShorthand {
				t.Errorf("Shorthand() = %q, want %q", got, tc.wantShorthand)
			}
			if got := f.Usage(); got != tc.wantUsage {
				t.Errorf("Usage() = %q, want %q", got, tc.wantUsage)
			}
			if got := f.Kind(); got != tc.wantKind {
				t.Errorf("Kind() = %v, want %v", got, tc.wantKind)
			}
			if got := f.DefaultValue(); !reflect.DeepEqual(got, tc.wantDefault) {
				t.Errorf("DefaultValue() = %#v, want %#v", got, tc.wantDefault)
			}
			if got := f.Inherited(); got != tc.wantInherited {
				t.Errorf("Inherited() = %t, want %t", got, tc.wantInherited)
			}
		})
	}
}

func TestFlagKindString(t *testing.T) {
	tests := []struct {
		kind spec.FlagKind
		want string
	}{
		{spec.BoolKind, "bool"},
		{spec.StringKind, "string"},
		{spec.IntKind, "int"},
		{spec.DurationKind, "duration"},
		{spec.StringSliceKind, "stringslice"},
		{spec.Int64Kind, "int64"},
		{spec.StringArrayKind, "stringarray"},
		{spec.FlagKind(8), "FlagKind(8)"},
		{spec.FlagKind(0), "FlagKind(0)"},
	}
	for _, tc := range tests {
		if got := tc.kind.String(); got != tc.want {
			t.Errorf("FlagKind(%d).String() = %q, want %q", int(tc.kind), got, tc.want)
		}
	}
}

func TestFlagGetReadsTheInvocation(t *testing.T) {
	asJSON := spec.BoolFlag("json", "print JSON")
	output := spec.StringFlag("output", "format", spec.Default("text"))
	retries := spec.IntFlag("retries", "attempts", spec.Default(3))

	inv := spec.NewInvocation(nil, nil, map[string]any{
		"json":    true,
		"output":  "yaml",
		"retries": 7,
	})
	if got := asJSON.Get(inv); !got {
		t.Errorf("json Get = %t, want true", got)
	}
	if got := output.Get(inv); got != "yaml" {
		t.Errorf("output Get = %q, want %q", got, "yaml")
	}
	if got := retries.Get(inv); got != 7 {
		t.Errorf("retries Get = %d, want 7", got)
	}
}

func TestFlagGetFallsBackToTheDefault(t *testing.T) {
	output := spec.StringFlag("output", "format", spec.Default("text"))
	retries := spec.IntFlag("retries", "attempts", spec.Default(3))
	verbose := spec.BoolFlag("verbose", "log more", spec.Default(true))

	tests := []struct {
		name string
		inv  *spec.Invocation
	}{
		{"nil invocation", nil},
		{"zero invocation", &spec.Invocation{}},
		{"nil values", spec.NewInvocation(nil, nil, nil)},
		{"missing keys", spec.NewInvocation(nil, nil, map[string]any{"other": "x"})},
		{"mismatched types", spec.NewInvocation(nil, nil, map[string]any{
			"output": 5, "retries": "7", "verbose": "false",
		})},
		{"nil values in map", spec.NewInvocation(nil, nil, map[string]any{
			"output": nil, "retries": nil, "verbose": nil,
		})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := output.Get(tc.inv); got != "text" {
				t.Errorf("output Get = %q, want %q", got, "text")
			}
			if got := retries.Get(tc.inv); got != 3 {
				t.Errorf("retries Get = %d, want 3", got)
			}
			if got := verbose.Get(tc.inv); !got {
				t.Errorf("verbose Get = %t, want true", got)
			}
		})
	}
}

func TestFlagGetWithoutDefaultIsZero(t *testing.T) {
	inv := spec.NewInvocation(nil, nil, nil)
	if got := spec.BoolFlag("b", "").Get(inv); got {
		t.Errorf("bool Get = %t, want false", got)
	}
	if got := spec.StringFlag("s", "").Get(inv); got != "" {
		t.Errorf("string Get = %q, want empty", got)
	}
	if got := spec.IntFlag("i", "").Get(inv); got != 0 {
		t.Errorf("int Get = %d, want 0", got)
	}
	if got := spec.DurationFlag("d", "").Get(inv); got != 0 {
		t.Errorf("duration Get = %v, want 0", got)
	}
	if got := spec.StringSliceFlag("l", "").Get(inv); got != nil {
		t.Errorf("string slice Get = %#v, want nil", got)
	}
	if got := spec.Int64Flag("n", "").Get(inv); got != 0 {
		t.Errorf("int64 Get = %d, want 0", got)
	}
}

func TestFlagGetReadsTheInvocationForEveryKind(t *testing.T) {
	timeout := spec.DurationFlag("timeout", "", spec.Default(time.Second))
	files := spec.StringSliceFlag("files", "", spec.Default([]string{"x"}))
	size := spec.Int64Flag("size", "", spec.Default(int64(1)))

	inv := spec.NewInvocation(nil, nil, map[string]any{
		"timeout": 2 * time.Minute,
		"files":   []string{"a", "b"},
		"size":    int64(1 << 40),
	})
	if got := timeout.Get(inv); got != 2*time.Minute {
		t.Errorf("timeout Get = %v, want 2m", got)
	}
	if got := files.Get(inv); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("files Get = %#v, want [a b]", got)
	}
	if got := size.Get(inv); got != 1<<40 {
		t.Errorf("size Get = %d, want %d", got, int64(1<<40))
	}
}

func TestStringSliceFlagEmptyIsNil(t *testing.T) {
	files := spec.StringSliceFlag("files", "")
	tests := []struct {
		name string
		inv  *spec.Invocation
	}{
		{"nil invocation", nil},
		{"unset", spec.NewInvocation(nil, nil, nil)},
		{"set to an empty slice", spec.NewInvocation(nil, nil, map[string]any{"files": []string{}})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := files.Get(tc.inv); got != nil {
				t.Errorf("Get = %#v, want nil", got)
			}
		})
	}
}

func TestStringSliceFlagDefaultIsNotAliased(t *testing.T) {
	want := []string{"a", "b"}

	t.Run("slice passed to Default", func(t *testing.T) {
		in := []string{"a", "b"}
		f := spec.StringSliceFlag("files", "", spec.Default(in))
		in[0] = "changed"
		if got := f.Default(); !reflect.DeepEqual(got, want) {
			t.Errorf("Default() = %#v, want %#v", got, want)
		}
	})
	t.Run("Get", func(t *testing.T) {
		f := spec.StringSliceFlag("files", "", spec.Default([]string{"a", "b"}))
		got := f.Get(nil)
		got[0] = "changed"
		_ = append(got[:1], "appended")
		if got := f.Get(nil); !reflect.DeepEqual(got, want) {
			t.Errorf("Get(nil) after an edit = %#v, want %#v", got, want)
		}
	})
	t.Run("Default", func(t *testing.T) {
		f := spec.StringSliceFlag("files", "", spec.Default([]string{"a", "b"}))
		got := f.Default()
		got[0] = "changed"
		_ = append(got[:1], "appended")
		if got := f.Default(); !reflect.DeepEqual(got, want) {
			t.Errorf("Default() after an edit = %#v, want %#v", got, want)
		}
	})
	t.Run("DefaultValue", func(t *testing.T) {
		f := spec.StringSliceFlag("files", "", spec.Default([]string{"a", "b"}))
		got, ok := f.DefaultValue().([]string)
		if !ok {
			t.Fatalf("DefaultValue() = %T, want []string", f.DefaultValue())
		}
		got[0] = "changed"
		_ = append(got[:1], "appended")
		if got := f.DefaultValue(); !reflect.DeepEqual(got, want) {
			t.Errorf("DefaultValue() after an edit = %#v, want %#v", got, want)
		}
	})
}

func TestStringSliceFlagGetIsNotAliasedAcrossInvocations(t *testing.T) {
	files := spec.StringSliceFlag("files", "")
	inv := spec.NewInvocation(nil, nil, map[string]any{"files": []string{"a", "b"}})
	got := files.Get(inv)
	got[0] = "changed"
	if got := files.Get(inv); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("Get after an edit = %#v, want [a b]", got)
	}
}

func TestFlagMistypedDefaultIsIgnored(t *testing.T) {
	f := spec.StringFlag("output", "format", spec.Default(5))
	if got := f.Default(); got != "" {
		t.Errorf("Default() = %q, want empty", got)
	}
	if got := f.Get(nil); got != "" {
		t.Errorf("Get(nil) = %q, want empty", got)
	}
}

func TestFlagUntypedConstantDefaultIsIgnored(t *testing.T) {
	timeout := spec.DurationFlag("timeout", "", spec.Default(5))
	if got := timeout.Get(nil); got != 0 {
		t.Errorf("duration Get(nil) = %v, want 0", got)
	}
	size := spec.Int64Flag("size", "", spec.Default(5))
	if got := size.Get(nil); got != 0 {
		t.Errorf("int64 Get(nil) = %d, want 0", got)
	}
	files := spec.StringSliceFlag("files", "", spec.Default("a"))
	if got := files.Get(nil); got != nil {
		t.Errorf("string slice Get(nil) = %#v, want nil", got)
	}
}

func TestFlagGetSetValueEqualToZeroOverridesDefault(t *testing.T) {
	verbose := spec.BoolFlag("verbose", "log more", spec.Default(true))
	inv := spec.NewInvocation(nil, nil, map[string]any{"verbose": false})
	if got := verbose.Get(inv); got {
		t.Errorf("Get = %t, want false", got)
	}
}

func TestShorthandAcceptsOnlyASCIILettersAndDigits(t *testing.T) {
	tests := []struct {
		shorthand string
		valid     bool
	}{
		{"a", true}, {"m", true}, {"z", true},
		{"A", true}, {"M", true}, {"Z", true},
		{"0", true}, {"5", true}, {"9", true},
		{"`", false}, {"{", false},
		{"@", false}, {"[", false},
		{"/", false}, {":", false},
		{"-", false}, {"_", false}, {" ", false},
		{"é", false},
	}
	for _, tc := range tests {
		t.Run(tc.shorthand, func(t *testing.T) {
			cmd := &spec.Command{
				Name:  "tool",
				Run:   func(context.Context, *spec.Invocation) error { return nil },
				Flags: []spec.Flag{spec.BoolFlag("all", "", spec.Shorthand(tc.shorthand))},
			}
			err := cmd.Validate()
			if tc.valid && err != nil {
				t.Errorf("Validate() = %v, want nil for shorthand %q", err, tc.shorthand)
			}
			if !tc.valid && err == nil {
				t.Errorf("Validate() = nil, want an error for shorthand %q", tc.shorthand)
			}
		})
	}
}

func TestFlagIsSetReadsTheExplicitFlags(t *testing.T) {
	asJSON := spec.BoolFlag("json", "print JSON")
	output := spec.StringFlag("output", "format", spec.Default("text"))
	retries := spec.IntFlag("retries", "attempts")
	values := map[string]any{"json": false, "output": "text", "retries": 0}

	tests := []struct {
		name                  string
		inv                   *spec.Invocation
		json, output, retries bool
	}{
		{"nil invocation", nil, false, false, false},
		{"no option", spec.NewInvocation(nil, nil, values), false, false, false},
		{"default values given explicitly", spec.NewInvocation(nil, nil, values,
			spec.ExplicitFlags("json", "output")), true, true, false},
		{"names given across options", spec.NewInvocation(nil, nil, values,
			spec.ExplicitFlags("json"), nil, spec.ExplicitFlags("retries")), true, false, true},
		{"set without a value", spec.NewInvocation(nil, nil, nil,
			spec.ExplicitFlags("json", "output", "retries")), false, false, false},
		{"set with a value of another type", spec.NewInvocation(nil, nil,
			map[string]any{"json": "yes", "output": 1, "retries": true},
			spec.ExplicitFlags("json", "output", "retries")), false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := asJSON.IsSet(tt.inv); got != tt.json {
				t.Errorf("json IsSet = %t, want %t", got, tt.json)
			}
			if got := output.IsSet(tt.inv); got != tt.output {
				t.Errorf("output IsSet = %t, want %t", got, tt.output)
			}
			if got := retries.IsSet(tt.inv); got != tt.retries {
				t.Errorf("retries IsSet = %t, want %t", got, tt.retries)
			}
		})
	}
}
