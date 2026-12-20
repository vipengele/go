package filestore

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// tempPrefix starts the name of a file being written. It is not a 64-character hex string, so
// diskNames never lists one.
const tempPrefix = "tmp-"

// A disk file holds the name length (4 bytes, big endian), the name, the version length (4 bytes,
// big endian), the version, the content and a CRC-32 (IEEE) of everything before it. A file cut
// short or altered fails the checksum and reads as absent.
const (
	lengthSize   = 4
	checksumSize = 4
)

// diskPath is the file holding name in dir. The file name is the hex SHA-256 of the name, a fixed
// 64 characters, so a name never selects a path outside dir and no name is too long for a path
// component. The name itself is stored in the file.
func diskPath(dir, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(dir, hex.EncodeToString(sum[:]))
}

func encodeDisk(name string, content []byte, version string) []byte {
	buf := make([]byte, 0, 2*lengthSize+len(name)+len(version)+len(content)+checksumSize)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(name))) //nolint:gosec // a name is far below 4 GiB
	buf = append(buf, name...)
	buf = binary.BigEndian.AppendUint32(buf, uint32(len(version))) //nolint:gosec // a version is far below 4 GiB
	buf = append(buf, version...)
	buf = append(buf, content...)
	return binary.BigEndian.AppendUint32(buf, crc32.ChecksumIEEE(buf))
}

func decodeDisk(data []byte) (name string, content []byte, version string, ok bool) {
	if len(data) < 2*lengthSize+checksumSize {
		return "", nil, "", false
	}
	body, sum := data[:len(data)-checksumSize], data[len(data)-checksumSize:]
	if crc32.ChecksumIEEE(body) != binary.BigEndian.Uint32(sum) {
		return "", nil, "", false
	}
	nameBytes, body, ok := cutField(body)
	if !ok {
		return "", nil, "", false
	}
	versionBytes, body, ok := cutField(body)
	if !ok {
		return "", nil, "", false
	}
	return string(nameBytes), body, string(versionBytes), true
}

// cutField splits a length-prefixed field off the front of body.
func cutField(body []byte) (field, rest []byte, ok bool) {
	if len(body) < lengthSize {
		return nil, nil, false
	}
	n := uint64(binary.BigEndian.Uint32(body))
	body = body[lengthSize:]
	if n > uint64(len(body)) {
		return nil, nil, false
	}
	return body[:n], body[n:], true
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
	if _, err = tmp.Write(encodeDisk(name, content, version)); err != nil {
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
// corrupt file, or one that stores a different name, reads as absent.
func readDisk(dir, name string) (content []byte, version string, ok bool) {
	data, err := os.ReadFile(diskPath(dir, name))
	if err != nil {
		return nil, "", false
	}
	stored, content, version, ok := decodeDisk(data)
	if !ok || stored != name {
		return nil, "", false
	}
	return content, version, true
}

// removeDisk deletes the copy of name in dir. A copy that is already absent is not an error.
func removeDisk(dir, name string) error {
	err := os.Remove(diskPath(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(dir)
}

// diskNames lists, sorted, the stored names in dir that begin with prefix. Entries whose file name
// is not a 64-character hex string, such as temporary files, and files that fail to decode are
// skipped.
func diskNames(dir, prefix string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if !e.Type().IsRegular() || !isDiskFileName(e.Name()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if name, _, _, ok := decodeDisk(data); ok && strings.HasPrefix(name, prefix) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func isDiskFileName(s string) bool {
	if len(s) != 2*sha256.Size {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
