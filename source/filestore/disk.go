package filestore

import (
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// tempPrefix starts the name of a file being written. It is not hex, so diskNames never lists one.
const tempPrefix = "tmp-"

// A disk file holds the version length (4 bytes, big endian), the version, the content and a
// CRC-32 (IEEE) of everything before it. A file cut short or altered fails the checksum and reads
// as absent.
const (
	lengthSize   = 4
	checksumSize = 4
)

// diskPath is the file holding name in dir. The file name is the hex of the name's bytes, so a
// name never selects a path outside dir.
func diskPath(dir, name string) string {
	return filepath.Join(dir, hex.EncodeToString([]byte(name)))
}

func encodeDisk(content []byte, version string) []byte {
	buf := make([]byte, 0, lengthSize+len(version)+len(content)+checksumSize)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(version))) //nolint:gosec // a version is far below 4 GiB
	buf = append(buf, version...)
	buf = append(buf, content...)
	return binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
}

func decodeDisk(data []byte) (content []byte, version string, ok bool) {
	if len(data) < lengthSize+checksumSize {
		return nil, "", false
	}
	body, sum := data[:len(data)-checksumSize], data[len(data)-checksumSize:]
	if crc32.ChecksumIEEE(body) != binary.BigEndian.Uint32(sum) {
		return nil, "", false
	}
	versionLen := uint64(binary.BigEndian.Uint32(body))
	body = body[lengthSize:]
	if versionLen > uint64(len(body)) {
		return nil, "", false
	}
	return body[versionLen:], string(body[:versionLen]), true
}

// writeDisk stores content and version for name in dir, replacing any earlier copy. The file is
// written to a temporary file, synced and renamed over the target, so a failure leaves the earlier
// copy or none, never a partial file.
func writeDisk(dir, name string, content []byte, version string) (err error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, tempPrefix+"*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = tmp.Close()
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(encodeDisk(content, version)); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), diskPath(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

// readDisk returns the content and version stored for name in dir. A missing, truncated or
// corrupt file reads as absent.
func readDisk(dir, name string) (content []byte, version string, ok bool) {
	data, err := os.ReadFile(diskPath(dir, name))
	if err != nil {
		return nil, "", false
	}
	return decodeDisk(data)
}

// diskNames lists, sorted, the names in dir that begin with prefix. Entries that are not the hex of
// a name, such as temporary files, are skipped.
func diskNames(dir, prefix string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := hex.DecodeString(e.Name())
		if err != nil || len(raw) == 0 {
			continue
		}
		if name := string(raw); strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}
