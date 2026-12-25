// Package openapi serves the operations of OpenAPI 3.1 documents through httpserver and refuses
// everything else.
//
// The API must be given to httpserver.New itself: served any other way, it answers every request 500.
package openapi
