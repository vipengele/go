package conversational

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
)

// PromptDigest returns "sha256:" and the hex SHA-256 of the text of the prompt's blocks, in order. Each
// block is length-prefixed, so the same text split differently across blocks digests differently. The Cache
// marks are not part of the digest.
func PromptDigest(p Prompt) string {
	h := sha256.New()
	writeLen(h, len(p))
	for _, t := range p {
		writeString(h, t.Text)
	}
	return digestOf(h)
}

// ToolSetDigest returns "sha256:" and the hex SHA-256 of the name, description and schema of each tool, in
// the set's order. Every field is length-prefixed. The Uncached marks are not part of the digest.
func ToolSetDigest(s ToolSet) string {
	h := sha256.New()
	writeLen(h, len(s.tools))
	for _, t := range s.tools {
		writeString(h, t.spec.Name)
		writeString(h, t.spec.Description)
		writeString(h, string(t.spec.schema))
	}
	return digestOf(h)
}

func writeLen(h hash.Hash, n int) {
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(n)))
}

func writeString(h hash.Hash, s string) {
	writeLen(h, len(s))
	h.Write([]byte(s))
}

func digestOf(h hash.Hash) string {
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}
