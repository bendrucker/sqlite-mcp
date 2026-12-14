//go:build !sqlite_omit_load_extension

package sandbox

// SQLite's authorizer has no action for extension loading, so the build leaves
// the extension loader out entirely. Build and test with:
//
//	go build -tags sqlite_omit_load_extension ./...
//
// or use the Makefile, which sets it.
var _ = buildWithTagSqliteOmitLoadExtension
