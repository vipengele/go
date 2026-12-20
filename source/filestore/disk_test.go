package filestore

import (
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestDiskRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cache")
	if err := writeDisk(dir, "a/b", []byte("content"), "v1"); err != nil {
		t.Fatal(err)
	}
	if err := writeDisk(dir, "a/b", []byte("newer"), "v2"); err != nil {
		t.Fatal(err)
	}
	content, version, ok := readDisk(dir, "a/b")
	if !ok || string(content) != "newer" || version != "v2" {
		t.Fatalf("got %q, %q, %v", content, version, ok)
	}
	if _, _, ok := readDisk(dir, "missing"); ok {
		t.Fatal("missing name read as present")
	}
	if err := writeDisk(dir, "empty", nil, ""); err != nil {
		t.Fatal(err)
	}
	if content, version, ok := readDisk(dir, "empty"); !ok || len(content) != 0 || version != "" {
		t.Fatalf("got %q, %q, %v", content, version, ok)
	}
}

func TestDiskNameStaysInsideDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cache")
	for _, name := range []string{"../escape", "a/../../b", "/abs", ".."} {
		if err := writeDisk(dir, name, []byte("x"), "v"); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := readDisk(dir, name); !ok {
			t.Fatalf("%q not read back", name)
		}
	}
	if got := dirEntries(t, root); !slices.Equal(got, []string{"cache"}) {
		t.Fatalf("root holds %v", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("dir holds %d entries", len(entries))
	}
	for _, e := range entries {
		if !e.Type().IsRegular() {
			t.Fatalf("%s is not a regular file", e.Name())
		}
	}
}

func TestDiskTruncatedAndCorruptReadAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := writeDisk(dir, "n", []byte("some content"), "v1"); err != nil {
		t.Fatal(err)
	}
	path := diskPath(dir, "n")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, cut := range []int{0, 3, len(data) - 1} {
		if err := os.WriteFile(path, data[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, ok := readDisk(dir, "n"); ok {
			t.Fatalf("file cut to %d bytes read as present", cut)
		}
	}
	corrupt := slices.Clone(data)
	corrupt[len(corrupt)/2] ^= 0xff
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := readDisk(dir, "n"); ok {
		t.Fatal("corrupt file read as present")
	}
}

func TestDiskFailedWriteLeavesNoPartialFile(t *testing.T) {
	dir := t.TempDir()
	// A directory squatting on the target makes the rename fail after the temp file is written.
	if err := os.Mkdir(diskPath(dir, "n"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := writeDisk(dir, "n", []byte("x"), "v"); err == nil {
		t.Fatal("write over a directory succeeded")
	}
	if got := dirEntries(t, dir); !slices.Equal(got, []string{filepath.Base(diskPath(dir, "n"))}) {
		t.Fatalf("dir holds %v", got)
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeDisk(file, "n", []byte("x"), "v"); err == nil {
		t.Fatal("write into a regular file succeeded")
	}
}

func TestDiskNamesByPrefix(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"cfg/b", "cfg/a", "other"} {
		if err := writeDisk(dir, name, []byte("x"), "v"); err != nil {
			t.Fatal(err)
		}
	}
	for _, junk := range []string{"tmp-123", "not-hex", "abc", strings.Repeat("ab", 32)} {
		if err := os.WriteFile(filepath.Join(dir, junk), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := diskNames(dir, "cfg/"); !slices.Equal(got, []string{"cfg/a", "cfg/b"}) {
		t.Fatalf("got %v", got)
	}
	if got := diskNames(dir, ""); !slices.Equal(got, []string{"cfg/a", "cfg/b", "other"}) {
		t.Fatalf("got %v", got)
	}
	if got := diskNames(filepath.Join(dir, "absent"), ""); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestDiskLongName(t *testing.T) {
	dir := t.TempDir()
	name := "cfg/" + strings.Repeat("n", 296)
	if err := writeDisk(dir, name, []byte("x"), "v"); err != nil {
		t.Fatal(err)
	}
	if content, version, ok := readDisk(dir, name); !ok || string(content) != "x" || version != "v" {
		t.Fatalf("got %q, %q, %v", content, version, ok)
	}
	if got := diskNames(dir, "cfg/"); !slices.Equal(got, []string{name}) {
		t.Fatalf("got %v", got)
	}
}

func TestDiskRemove(t *testing.T) {
	dir := t.TempDir()
	if err := writeDisk(dir, "n", []byte("x"), "v"); err != nil {
		t.Fatal(err)
	}
	if err := removeDisk(dir, "n"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := readDisk(dir, "n"); ok {
		t.Fatal("removed name read as present")
	}
	if err := removeDisk(dir, "n"); err != nil {
		t.Fatalf("removing a missing copy: %v", err)
	}
	if err := removeDisk(filepath.Join(dir, "absent"), "n"); err != nil {
		t.Fatalf("removing from a missing dir: %v", err)
	}
}

func TestDiskStoredNameMismatchReadsAbsent(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(diskPath(dir, "n"), encodeDisk("other", []byte("x"), "v"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := readDisk(dir, "n"); ok {
		t.Fatal("file storing another name read as present")
	}
}

// withChecksum appends the CRC-32 a disk file ends with, so body reaches the field parsing.
func withChecksum(body []byte) []byte {
	return binary.BigEndian.AppendUint32(slices.Clone(body), crc32.ChecksumIEEE(body))
}

func TestDiskDecodeEmptyFields(t *testing.T) {
	name, content, version, ok := decodeDisk(encodeDisk("", nil, ""))
	if !ok || name != "" || len(content) != 0 || version != "" {
		t.Fatalf("got %q, %q, %q, %v", name, content, version, ok)
	}
}

func TestDiskDecodeLongVersionAndContent(t *testing.T) {
	version := strings.Repeat("v", 100)
	content := []byte(strings.Repeat("c", 100))
	name, gotContent, gotVersion, ok := decodeDisk(encodeDisk("n", nil, version))
	if !ok || name != "n" || len(gotContent) != 0 || gotVersion != version {
		t.Fatalf("got %q, %q, %q, %v", name, gotContent, gotVersion, ok)
	}
	name, gotContent, gotVersion, ok = decodeDisk(encodeDisk("n", content, "v"))
	if !ok || name != "n" || string(gotContent) != string(content) || gotVersion != "v" {
		t.Fatalf("got %q, %q, %q, %v", name, gotContent, gotVersion, ok)
	}
}

func TestDiskEncodeAllocatesOnce(t *testing.T) {
	content := []byte("content")
	if n := testing.AllocsPerRun(10, func() { encodeDisk("name", content, "version") }); n != 1 {
		t.Fatalf("encodeDisk allocates %v times, want 1", n)
	}
}

func TestDiskDecodeFailureReturnsZeroValues(t *testing.T) {
	valid := encodeDisk("n", []byte("c"), "v")
	corrupt := slices.Clone(valid)
	corrupt[len(corrupt)-1] ^= 0xff
	nameTooLong := withChecksum([]byte{0, 0, 0, 9, 'n'})
	versionTooLong := withChecksum([]byte{0, 0, 0, 1, 'n', 0, 0, 0, 9, 'v'})
	for label, data := range map[string][]byte{
		"empty":            nil,
		"shorter than min": valid[:2*lengthSize+checksumSize-1],
		"bad checksum":     corrupt,
		"name too long":    nameTooLong,
		"version too long": versionTooLong,
	} {
		name, content, version, ok := decodeDisk(data)
		if ok || name != "" || content != nil || version != "" {
			t.Errorf("%s: got %q, %q, %q, %v", label, name, content, version, ok)
		}
	}
}

func TestDiskReadFailureReturnsZeroValues(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(diskPath(dir, "other"), encodeDisk("n", []byte("x"), "v"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(diskPath(dir, "corrupt"), []byte("not a disk file"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"missing", "other", "corrupt"} {
		content, version, ok := readDisk(dir, name)
		if ok || content != nil || version != "" {
			t.Errorf("%s: got %q, %q, %v", name, content, version, ok)
		}
	}
}

func TestDiskRemoveReportsAFailedRemoval(t *testing.T) {
	dir := t.TempDir()
	// A non-empty directory squatting on the copy's path cannot be removed.
	squat := diskPath(dir, "n")
	if err := os.MkdirAll(filepath.Join(squat, "child"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := removeDisk(dir, "n"); err == nil {
		t.Fatal("removing a non-empty directory succeeded")
	}
}

func TestDiskNamesSkipsAValidFileWithAShortHexName(t *testing.T) {
	dir := t.TempDir()
	if err := writeDisk(dir, "cfg/a", []byte("x"), "v"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "abcd"), encodeDisk("cfg/b", []byte("x"), "v"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := diskNames(dir, ""); !slices.Equal(got, []string{"cfg/a"}) {
		t.Fatalf("got %v", got)
	}
}
