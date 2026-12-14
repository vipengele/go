package migrate

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
	"testing/fstest"
)

func file(content string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte(content)}
}

func TestLoad(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		fsys     fstest.MapFS
		versions []int64
		names    []string
		wantErr  string
	}{
		{
			name:     "orders versions numerically",
			fsys:     fstest.MapFS{"10_c.sql": file("c"), "0002_b.sql": file("b"), "1_a.sql": file("a")},
			versions: []int64{1, 2, 10},
			names:    []string{"a", "b", "c"},
		},
		{
			name:    "duplicate version",
			fsys:    fstest.MapFS{"001_a.sql": file("a"), "1_b.sql": file("b")},
			wantErr: "share version 1",
		},
		{
			name:    "no version",
			fsys:    fstest.MapFS{"init.sql": file("a")},
			wantErr: "init.sql is not named",
		},
		{
			name:    "version not numeric",
			fsys:    fstest.MapFS{"v1_init.sql": file("a")},
			wantErr: "v1_init.sql is not named",
		},
		{
			name:    "empty name",
			fsys:    fstest.MapFS{"1_.sql": file("a")},
			wantErr: "1_.sql is not named",
		},
		{
			name:    "version overflows",
			fsys:    fstest.MapFS{"99999999999999999999_a.sql": file("a")},
			wantErr: "not a 64-bit integer",
		},
		{
			name:     "other extensions ignored",
			fsys:     fstest.MapFS{"1_a.sql": file("a"), "README.md": file("x"), "2_b.sql.bak": file("x")},
			versions: []int64{1},
			names:    []string{"a"},
		},
		{
			name:     "subdirectories ignored",
			fsys:     fstest.MapFS{"1_a.sql": file("a"), "old/2_b.sql": file("b"), "3_c.sql/x": file("x")},
			versions: []int64{1},
			names:    []string{"a"},
		},
		{
			name: "empty",
			fsys: fstest.MapFS{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := load(tt.fsys)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("load() error = %v, want one containing %q", err, tt.wantErr)
				}

				return
			}

			if err != nil {
				t.Fatalf("load() error = %v", err)
			}

			if len(got) != len(tt.versions) {
				t.Fatalf("load() = %d migrations, want %d", len(got), len(tt.versions))
			}

			for i, m := range got {
				if m.Version != tt.versions[i] || m.Name != tt.names[i] {
					t.Errorf("migration %d = %d_%s, want %d_%s", i, m.Version, m.Name, tt.versions[i], tt.names[i])
				}
			}
		})
	}
}

func TestLoadNormalisesLineEndings(t *testing.T) {
	t.Parallel()

	const lf = "create table a (id int);\nselect 1;\n"

	got, err := load(fstest.MapFS{
		"1_lf.sql":   file(lf),
		"2_crlf.sql": file(strings.ReplaceAll(lf, "\n", "\r\n")),
	})
	if err != nil {
		t.Fatalf("load() error = %v", err)
	}

	sum := sha256.Sum256([]byte(lf))
	want := hex.EncodeToString(sum[:])

	for _, m := range got {
		if m.SQL != lf {
			t.Errorf("%s SQL = %q, want %q", m.Name, m.SQL, lf)
		}

		if m.Checksum != want {
			t.Errorf("%s checksum = %s, want %s", m.Name, m.Checksum, want)
		}
	}
}

func TestLoadNoTransactionMarker(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		want    bool
	}{
		{name: "first line", content: "-- migrate:no-transaction\ncreate index concurrently i on t (c);\n", want: true},
		{name: "first line with CRLF", content: "-- migrate:no-transaction\r\ncreate index concurrently i on t (c);\r\n", want: true},
		{name: "only line", content: "-- migrate:no-transaction", want: true},
		{name: "absent", content: "create table t (c int);\n"},
		{name: "not first line", content: "select 1;\n-- migrate:no-transaction\n"},
		{name: "other comment", content: "-- migrate:no-transactions\nselect 1;\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := load(fstest.MapFS{"1_m.sql": file(tt.content)})
			if err != nil {
				t.Fatalf("load() error = %v", err)
			}

			if got[0].NoTransaction != tt.want {
				t.Fatalf("NoTransaction = %t, want %t", got[0].NoTransaction, tt.want)
			}
		})
	}
}
