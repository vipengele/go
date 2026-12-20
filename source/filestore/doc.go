// Package filestore reads named files from a store and keeps them current while a service runs.
// A Store gives the bytes of a name with a file version, says whether a file changed since a
// version it was read at, and lists the names under a prefix. It knows nothing of what a file
// holds.
package filestore
