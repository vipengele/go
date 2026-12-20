// Package filestore reads named files from a store and keeps them current while a service runs.
// A Store gives the bytes of a name with a file version, says whether a file changed since a
// version it was read at, and lists the names under a prefix. It knows nothing of what a file
// holds.
//
// A Cache holds the files a service registers by name or by prefix. Load reads each one and Run
// polls the store every Config.Interval for new versions. A Hook validates each new version
// before the Cache serves it; a version the hook refuses, a failed read or a missing file leaves
// the last accepted copy in force. A file served through a prefix, and not registered by name, is
// revoked once the store lists every registered prefix covering it and none of those listings
// holds it: it stops being served and its disk copy is deleted. A listing that fails revokes
// nothing, and no hook runs for a revocation: Get returning false is the only signal. With
// Config.Dir set, each accepted file is also kept on disk, and Load falls back to that copy when
// the store cannot be read. Load fails for a prefix the store cannot list and no disk copy is
// under, and not for one the store lists as empty. Get
// returns the served copy and is safe to call from any goroutine.
//
// The memstore package is an in-memory Store, and storetest holds the conformance suite every
// Store passes.
package filestore
